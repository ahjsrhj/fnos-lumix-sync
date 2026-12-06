package syncengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type MediaItem struct {
	ImageID          string
	OriginalFileName string
	DateWithMS       string
	Size             int64
	RawSize          int64
	SlotInfo         string
}

type Source interface {
	ListMedia(context.Context, int) ([]MediaItem, error)
	OpenMedia(context.Context, MediaItem) (io.ReadCloser, error)
}

// IncrementalSource is an optional interface implemented by sources that can
// scan the camera from newest to oldest and stop as soon as the latest local
// photo is located.
type IncrementalSource interface {
	ListMediaAfter(ctx context.Context, pageSize int, isLocal func(MediaItem) bool) ([]MediaItem, error)
}

type SyncMode string

const (
	ModeFull        SyncMode = "full"
	ModeIncremental SyncMode = "incremental"
	ModeSelected    SyncMode = "selected"
)

type Config struct {
	CameraID     string
	TargetDir    string
	PageSize     int
	Concurrency  int
	MaxAttempts  int
	RetryBackoff time.Duration
	Mode         SyncMode
	OnProgress   func(Progress)
}

const (
	FileStateRunning   = "running"
	FileStateRetrying  = "retrying"
	FileStateCompleted = "completed"
	FileStateSkipped   = "skipped"
	FileStateFailed    = "failed"
)

// FileProgress describes one media item while it is being transferred and in
// the final event emitted for that item. Speed is measured in bytes per second.
type FileProgress struct {
	FileName    string    `json:"fileName"`
	State       string    `json:"state"`
	Index       int       `json:"index"`
	Total       int       `json:"total"`
	Size        int64     `json:"size,omitempty"`
	Transferred int64     `json:"transferred,omitempty"`
	Speed       int64     `json:"speed,omitempty"`
	Attempt     int       `json:"attempt,omitempty"`
	MaxAttempts int       `json:"maxAttempts,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt,omitempty"`
}

type Progress struct {
	Discovered int           `json:"discovered"`
	Completed  int           `json:"completed"`
	Skipped    int           `json:"skipped"`
	Failed     int           `json:"failed"`
	Current    *FileProgress `json:"current,omitempty"`
	Event      *FileProgress `json:"event,omitempty"`
}

// ItemFailure reports the file that stopped the sync after retries.
type ItemFailure struct {
	FileName string
	Attempts int
	Cause    error
}

func (failure *ItemFailure) Error() string {
	if failure.Attempts > 0 {
		return fmt.Sprintf("sync stopped after %d attempt(s) for %q", failure.Attempts, failure.FileName)
	}
	return fmt.Sprintf("sync stopped while preparing %q", failure.FileName)
}

func (failure *ItemFailure) Unwrap() error {
	return failure.Cause
}

type Engine struct {
	runMu    sync.Mutex
	source   Source
	store    *Store
	config   Config
	pathMu   sync.Mutex
	reserved map[string]struct{}
}

func New(source Source, store *Store, config Config) (*Engine, error) {
	if source == nil || store == nil {
		return nil, errors.New("source and store are required")
	}
	if config.CameraID == "" {
		return nil, errors.New("camera ID is required")
	}
	if config.TargetDir == "" {
		return nil, errors.New("target directory is required")
	}
	if config.Concurrency <= 0 {
		config.Concurrency = 1
	}
	if config.MaxAttempts <= 0 {
		config.MaxAttempts = 3
	}
	if config.RetryBackoff <= 0 {
		config.RetryBackoff = 250 * time.Millisecond
	}
	switch config.Mode {
	case "":
		config.Mode = ModeFull
	case ModeFull, ModeIncremental, ModeSelected:
	default:
		return nil, fmt.Errorf("unsupported sync mode %q", config.Mode)
	}
	return &Engine{source: source, store: store, config: config, reserved: make(map[string]struct{})}, nil
}

func (e *Engine) Sync(ctx context.Context) (Progress, error) {
	if !e.runMu.TryLock() {
		return Progress{}, errors.New("sync is already running")
	}
	defer e.runMu.Unlock()
	if err := validateTargetDir(e.config.TargetDir); err != nil {
		return Progress{}, err
	}
	e.restoreRecordedModTimes()
	local, err := buildLocalSnapshot(e.config.TargetDir, e.config.CameraID, e.store)
	if err != nil {
		return Progress{}, fmt.Errorf("inspect local directory: %w", err)
	}
	var items []MediaItem
	if e.config.Mode == ModeIncremental && !local.empty() {
		if incSource, ok := e.source.(IncrementalSource); ok {
			items, err = incSource.ListMediaAfter(ctx, e.config.PageSize, func(item MediaItem) bool {
				return local.matchesAnchor(e.config.CameraID, item)
			})
			if err != nil {
				return Progress{}, fmt.Errorf("discover incremental gallery: %w", err)
			}
			items = deduplicateOrdered(e.config.CameraID, items)
		} else {
			items, err = e.source.ListMedia(ctx, e.config.PageSize)
			if err != nil {
				return Progress{}, fmt.Errorf("discover gallery: %w", err)
			}
			items = deduplicateOrdered(e.config.CameraID, items)
			items = sliceAfterLatestLocal(e.config.CameraID, items, local)
		}
	} else {
		items, err = e.source.ListMedia(ctx, e.config.PageSize)
		if err != nil {
			return Progress{}, fmt.Errorf("discover gallery: %w", err)
		}
		items = deduplicateOrdered(e.config.CameraID, items)
	}
	progress := Progress{Discovered: len(items)}
	if e.config.OnProgress != nil {
		e.config.OnProgress(progress)
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	type syncJob struct {
		index int
		item  MediaItem
	}
	jobs := make(chan syncJob)
	var mu sync.Mutex
	var firstErr error
	var workers sync.WaitGroup
	for index := 0; index < e.config.Concurrency; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range jobs {
				item := job.item
				if runCtx.Err() != nil {
					continue
				}
				current := FileProgress{
					FileName:    item.OriginalFileName,
					State:       FileStateRunning,
					Index:       job.index + 1,
					Total:       progress.Discovered,
					Size:        item.Size,
					Attempt:     1,
					MaxAttempts: e.config.MaxAttempts,
					UpdatedAt:   time.Now().UTC(),
				}
				reportCurrent := func(state string, attempt int, transferred, speed int64) {
					mu.Lock()
					current.State = state
					current.Attempt = attempt
					current.Transferred = transferred
					current.Speed = speed
					current.UpdatedAt = time.Now().UTC()
					progress.Current = &current
					if e.config.OnProgress != nil {
						e.config.OnProgress(progress)
					}
					mu.Unlock()
				}
				mu.Lock()
				progress.Current = &current
				progress.Event = nil
				if e.config.OnProgress != nil {
					e.config.OnProgress(progress)
				}
				mu.Unlock()

				started := time.Now()
				result, itemErr := e.syncItem(runCtx, item, local, reportCurrent)
				mu.Lock()
				if result == syncFailed && runCtx.Err() != nil {
					progress.Current = nil
					progress.Event = nil
					if e.config.OnProgress != nil {
						e.config.OnProgress(progress)
					}
					mu.Unlock()
					continue
				}
				progress.Current = nil
				current.UpdatedAt = time.Now().UTC()
				switch result {
				case syncCompleted:
					progress.Completed++
					current.State = FileStateCompleted
					current.Transferred = item.Size
					if elapsed := time.Since(started).Seconds(); elapsed > 0 {
						current.Speed = int64(float64(item.Size) / elapsed)
					}
				case syncSkipped:
					progress.Skipped++
					current.State = FileStateSkipped
				case syncFailed:
					progress.Failed++
					current.State = FileStateFailed
					if firstErr == nil {
						if itemErr == nil {
							itemErr = errors.New("sync item failed")
						}
						firstErr = itemErr
					}
				}
				event := current
				progress.Event = &event
				if e.config.OnProgress != nil {
					e.config.OnProgress(progress)
				}
				progress.Event = nil
				if result == syncFailed {
					stop()
				}
				mu.Unlock()
			}
		}()
	}
sendItems:
	for index, item := range items {
		if runCtx.Err() != nil {
			break
		}
		select {
		case jobs <- syncJob{index: index, item: item}:
		case <-runCtx.Done():
			break sendItems
		}
	}
	close(jobs)
	workers.Wait()
	if firstErr != nil {
		return progress, firstErr
	}
	if err := ctx.Err(); err != nil {
		return progress, err
	}
	return progress, nil
}

func deduplicateOrdered(cameraID string, items []MediaItem) []MediaItem {
	seen := make(map[string]struct{}, len(items))
	result := make([]MediaItem, 0, len(items))
	for _, item := range items {
		key := DeduplicationKey(cameraID, item)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, item)
	}
	return result
}

func sliceAfterLatestLocal(cameraID string, items []MediaItem, local *localSnapshot) []MediaItem {
	for i := len(items) - 1; i >= 0; i-- {
		if local.matchesAnchor(cameraID, items[i]) {
			return items[i+1:]
		}
	}
	return items
}

type localSnapshot struct {
	targetDir    string
	byKey        map[string]string
	byNameSize   map[string]string
	diskFiles    map[string]int64
	mu           sync.Mutex
	claimedPaths map[string]string
}

func nameSizeKey(name string, size int64) string {
	return name + "\x00" + strconv.FormatInt(size, 10)
}

func buildLocalSnapshot(targetDir, cameraID string, store *Store) (*localSnapshot, error) {
	snapshot := &localSnapshot{
		targetDir:    targetDir,
		byKey:        make(map[string]string),
		byNameSize:   make(map[string]string),
		diskFiles:    make(map[string]int64),
		claimedPaths: make(map[string]string),
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(targetDir, name)
		info, statErr := os.Lstat(fullPath)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		snapshot.diskFiles[name] = info.Size()
	}
	for _, record := range store.List() {
		if record.CameraID != cameraID || record.Status != StatusCompleted {
			continue
		}
		if record.TargetPath == "" || !isWithin(targetDir, record.TargetPath) {
			continue
		}
		if !fileMatches(record.TargetPath, record.Size) {
			continue
		}
		absPath, _ := filepath.Abs(record.TargetPath)
		snapshot.byKey[record.Key] = record.TargetPath
		if record.OriginalFileName != "" && record.Size > 0 {
			snapshot.byNameSize[nameSizeKey(record.OriginalFileName, record.Size)] = record.TargetPath
		}
		if absPath != "" {
			snapshot.claimedPaths[absPath] = record.Key
		}
	}
	return snapshot, nil
}

func (s *localSnapshot) empty() bool {
	return len(s.diskFiles) == 0 && len(s.byKey) == 0
}

func (s *localSnapshot) matchesAnchor(cameraID string, item MediaItem) bool {
	key := DeduplicationKey(cameraID, item)
	if _, ok := s.byKey[key]; ok {
		return true
	}
	if item.OriginalFileName != "" && item.Size > 0 {
		if _, ok := s.byNameSize[nameSizeKey(item.OriginalFileName, item.Size)]; ok {
			return true
		}
		if name, err := safeFileName(item.OriginalFileName); err == nil {
			if size, ok := s.diskFiles[name]; ok && size == item.Size {
				return true
			}
		}
	}
	return false
}

// claimDiskFile checks if an untracked regular file with the exact original
// name and size already existed in TargetDir before this sync started, and
// claims it for key so another item with the same name and size cannot also
// skip against the same file.
func (s *localSnapshot) claimDiskFile(key string, item MediaItem) (string, bool) {
	if item.Size <= 0 {
		return "", false
	}
	name, err := safeFileName(item.OriginalFileName)
	if err != nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	size, ok := s.diskFiles[name]
	if !ok || size != item.Size {
		return "", false
	}
	candidate := filepath.Join(s.targetDir, name)
	if !isWithin(s.targetDir, candidate) {
		return "", false
	}
	absPath, _ := filepath.Abs(candidate)
	if owner, claimed := s.claimedPaths[absPath]; claimed && owner != key {
		return "", false
	}
	if !fileMatches(candidate, item.Size) {
		return "", false
	}
	s.claimedPaths[absPath] = key
	return candidate, true
}

type syncResult int

const (
	syncCompleted syncResult = iota
	syncSkipped
	syncFailed
)

func (e *Engine) syncItem(ctx context.Context, item MediaItem, local *localSnapshot, onUpdate func(state string, attempt int, transferred, speed int64)) (syncResult, error) {
	if onUpdate == nil {
		onUpdate = func(string, int, int64, int64) {}
	}
	key := DeduplicationKey(e.config.CameraID, item)
	now := time.Now().UTC()
	record, exists := e.store.Get(key)
	if exists && record.Status == StatusCompleted && isWithin(e.config.TargetDir, record.TargetPath) && fileMatches(record.TargetPath, item.Size) {
		e.restoreModTime(record.TargetPath, item.DateWithMS)
		return syncSkipped, nil
	}
	if existingPath, ok := local.claimDiskFile(key, item); ok {
		e.restoreModTime(existingPath, item.DateWithMS)
		if !exists {
			record = ItemRecord{Key: key, CameraID: e.config.CameraID, DiscoveredAt: now}
		}
		record.Slot = item.SlotInfo
		record.ImageID = item.ImageID
		record.OriginalFileName = item.OriginalFileName
		record.DateWithMS = item.DateWithMS
		record.Size = item.Size
		record.RawSize = item.RawSize
		record.TargetPath = existingPath
		record.Status = StatusCompleted
		record.LastError = ""
		record.CompletedAt = &now
		record.UpdatedAt = now
		_ = e.store.Put(record)
		return syncSkipped, nil
	}
	if !exists {
		record = ItemRecord{Key: key, CameraID: e.config.CameraID, DiscoveredAt: now}
	}
	record.Slot = item.SlotInfo
	record.ImageID = item.ImageID
	record.OriginalFileName = item.OriginalFileName
	record.DateWithMS = item.DateWithMS
	record.Size = item.Size
	record.RawSize = item.RawSize
	record.Status = StatusDownloading
	record.LastError = ""
	record.UpdatedAt = now
	path, err := e.destinationPath(item, record.TargetPath)
	if err != nil {
		record.Status = StatusFailed
		record.LastError = err.Error()
		_ = e.store.Put(record)
		return syncFailed, &ItemFailure{FileName: item.OriginalFileName, Cause: err}
	}
	record.TargetPath = path
	if err := e.store.Put(record); err != nil {
		e.releasePath(record.TargetPath)
		return syncFailed, &ItemFailure{FileName: item.OriginalFileName, Cause: err}
	}
	modifiedAt, _ := parseMediaModifiedAt(item.DateWithMS)

	for attempt := 1; attempt <= e.config.MaxAttempts; attempt++ {
		record.Attempts++
		record.UpdatedAt = time.Now().UTC()
		_ = e.store.Put(record)
		onUpdate(FileStateRunning, attempt, 0, 0)
		var stream io.ReadCloser
		stream, err = e.source.OpenMedia(ctx, item)
		if err == nil {
			if stream == nil {
				err = errors.New("empty media stream")
			} else {
				err = writeAtomicallyWithModTime(ctx, record.TargetPath, stream, item.Size, modifiedAt, func(transferred, speed int64) {
					onUpdate(FileStateRunning, attempt, transferred, speed)
				})
			}
		}
		if err == nil {
			break
		}
		record.LastError = "media download or file write failed"
		if ctx.Err() != nil || attempt == e.config.MaxAttempts {
			record.Status = StatusFailed
			record.UpdatedAt = time.Now().UTC()
			_ = e.store.Put(record)
			e.releasePath(record.TargetPath)
			return syncFailed, &ItemFailure{FileName: item.OriginalFileName, Attempts: attempt, Cause: err}
		}
		onUpdate(FileStateRetrying, attempt, 0, 0)
		select {
		case <-ctx.Done():
			record.Status = StatusFailed
			record.UpdatedAt = time.Now().UTC()
			_ = e.store.Put(record)
			e.releasePath(record.TargetPath)
			return syncFailed, &ItemFailure{FileName: item.OriginalFileName, Attempts: attempt, Cause: ctx.Err()}
		case <-time.After(e.retryDelay(attempt)):
		}
	}
	completed := time.Now().UTC()
	record.Status = StatusCompleted
	record.LastError = ""
	record.CompletedAt = &completed
	record.UpdatedAt = completed
	if err := e.store.Put(record); err != nil {
		e.releasePath(record.TargetPath)
		return syncFailed, &ItemFailure{FileName: item.OriginalFileName, Attempts: e.config.MaxAttempts, Cause: err}
	}
	e.releasePath(record.TargetPath)
	return syncCompleted, nil
}

// restoreRecordedModTimes repairs files downloaded by older versions that did
// not preserve the camera's capture time. It only touches completed records
// whose file still matches the recorded size.
func (e *Engine) restoreRecordedModTimes() {
	for _, record := range e.store.List() {
		if record.CameraID != e.config.CameraID || record.Status != StatusCompleted {
			continue
		}
		if record.TargetPath == "" || !isWithin(e.config.TargetDir, record.TargetPath) || !fileMatches(record.TargetPath, record.Size) {
			continue
		}
		e.restoreModTime(record.TargetPath, record.DateWithMS)
	}
}

func (e *Engine) restoreModTime(path, raw string) {
	modifiedAt, ok := parseMediaModifiedAt(raw)
	if !ok {
		return
	}
	_ = setFileModTime(path, modifiedAt)
}

// parseMediaModifiedAt accepts RFC3339 timestamps as well as the local
// wall-clock timestamps emitted by LUMIX cameras. Some models append an invalid
// offset such as "+127:127"; in that case the local date and time are still
// valid and match what USB copy reports.
func parseMediaModifiedAt(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed, true
	}
	prefix := mediaLocalDateTimePrefix(raw)
	if prefix == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"} {
		if parsed, err := time.ParseInLocation(layout, prefix, time.Local); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func mediaLocalDateTimePrefix(raw string) string {
	if len(raw) < 19 {
		return ""
	}
	prefix := raw[:19]
	if len(raw) > 19 && raw[19] == '.' {
		end := 20
		for end < len(raw) && end < 29 && raw[end] >= '0' && raw[end] <= '9' {
			end++
		}
		if end > 20 {
			prefix = raw[:end]
		}
	}
	return prefix
}

func setFileModTime(path string, modifiedAt time.Time) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.ModTime().Equal(modifiedAt) {
		return nil
	}
	return os.Chtimes(path, modifiedAt, modifiedAt)
}

// retryDelay grows the wait between download attempts exponentially so an overloaded
// camera gets room to recover instead of being hammered at a fixed interval.
func (e *Engine) retryDelay(attempt int) time.Duration {
	const maxBackoff = 30 * time.Second
	delay := e.config.RetryBackoff
	if delay <= 0 {
		delay = 250 * time.Millisecond
	}
	if attempt < 1 {
		attempt = 1
	}
	for step := 1; step < attempt; step++ {
		if delay >= maxBackoff {
			return maxBackoff
		}
		delay *= 2
	}
	if delay > maxBackoff {
		return maxBackoff
	}
	return delay
}

func DeduplicationKey(cameraID string, item MediaItem) string {
	value := strings.Join([]string{cameraID, item.SlotInfo, item.ImageID, item.OriginalFileName, strconv.FormatInt(item.Size, 10), strconv.FormatInt(item.RawSize, 10), item.DateWithMS}, "\x00")
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func validateTargetDir(path string) error {
	if path == "" || filepath.Clean(path) == "." {
		return errors.New("target directory must be explicit")
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(path, 0o750)
	}
	if err != nil {
		return fmt.Errorf("inspect target directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("target path is not a directory")
	}
	return nil
}

func (e *Engine) destinationPath(item MediaItem, previous string) (string, error) {
	name, err := safeFileName(item.OriginalFileName)
	if err != nil {
		return "", err
	}
	e.pathMu.Lock()
	defer e.pathMu.Unlock()
	if previous != "" && isWithin(e.config.TargetDir, previous) {
		if _, err := os.Lstat(previous); errors.Is(err, os.ErrNotExist) && !e.isReserved(previous) {
			e.reserved[previous] = struct{}{}
			return previous, nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect previous target: %w", err)
		}
	}
	candidate := filepath.Join(e.config.TargetDir, name)
	if !isWithin(e.config.TargetDir, candidate) {
		return "", errors.New("target path escapes target directory")
	}
	if _, err := os.Lstat(candidate); err == nil || e.isReserved(candidate) {
		for index := 1; ; index++ {
			candidate = filepath.Join(e.config.TargetDir, addSuffix(name, index))
			if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) && !e.isReserved(candidate) {
				break
			}
			if err != nil {
				return "", fmt.Errorf("inspect name conflict: %w", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect target file: %w", err)
	}
	e.reserved[candidate] = struct{}{}
	return candidate, nil
}

func (e *Engine) isReserved(path string) bool {
	_, ok := e.reserved[path]
	return ok
}

func (e *Engine) releasePath(path string) {
	e.pathMu.Lock()
	delete(e.reserved, path)
	e.pathMu.Unlock()
}

func safeFileName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return "", errors.New("invalid media file name")
	}
	if strings.ContainsRune(name, 0) {
		return "", errors.New("media file name contains NUL")
	}
	return name, nil
}

func isWithin(root, path string) bool {
	root, _ = filepath.Abs(root)
	path, _ = filepath.Abs(path)
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func addSuffix(name string, index int) string {
	extension := filepath.Ext(name)
	base := strings.TrimSuffix(name, extension)
	return base + " (" + strconv.Itoa(index) + ")" + extension
}

func fileMatches(path string, expected int64) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && expected > 0 && info.Size() == expected
}

func writeAtomically(ctx context.Context, path string, data io.ReadCloser, expected int64) error {
	return writeAtomicallyWithProgress(ctx, path, data, expected, nil)
}

func writeAtomicallyWithProgress(ctx context.Context, path string, data io.ReadCloser, expected int64, onProgress func(int64, int64)) error {
	return writeAtomicallyWithModTime(ctx, path, data, expected, time.Time{}, onProgress)
}

func writeAtomicallyWithModTime(ctx context.Context, path string, data io.ReadCloser, expected int64, modifiedAt time.Time, onProgress func(int64, int64)) error {
	closed := false
	defer func() {
		if !closed {
			_ = data.Close()
		}
	}()
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return fmt.Errorf("create media directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".lumix-*.part")
	if err != nil {
		return fmt.Errorf("create media temporary file: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	reader := io.Reader(&contextReader{ctx: ctx, reader: data})
	if onProgress != nil {
		reader = &progressReader{
			reader:     reader,
			onProgress: onProgress,
			lastTime:   time.Now(),
		}
	}
	if expected > 0 && expected < int64(^uint64(0)>>1) {
		reader = io.LimitReader(reader, expected+1)
	}
	written, err := io.Copy(temporary, reader)
	if err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write media temporary file: %w", err)
	}
	if ctx.Err() != nil {
		_ = temporary.Close()
		return ctx.Err()
	}
	if expected > 0 && written != expected {
		_ = temporary.Close()
		return errors.New("download length does not match expected size")
	}
	err = data.Close()
	closed = true
	if err != nil {
		_ = temporary.Close()
		return errors.New("close media stream failed")
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync media temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close media temporary file: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !modifiedAt.IsZero() {
		if err := os.Chtimes(temporaryName, modifiedAt, modifiedAt); err != nil {
			return fmt.Errorf("set media modification time: %w", err)
		}
	}
	if err := os.Link(temporaryName, path); err != nil {
		return fmt.Errorf("place media file without overwrite: %w", err)
	}
	return nil
}

type progressReader struct {
	reader      io.Reader
	onProgress  func(int64, int64)
	transferred int64
	lastBytes   int64
	lastTime    time.Time
}

func (reader *progressReader) Read(buffer []byte) (int, error) {
	count, err := reader.reader.Read(buffer)
	reader.transferred += int64(count)
	now := time.Now()
	if err == nil && now.Sub(reader.lastTime) < 250*time.Millisecond {
		return count, err
	}
	elapsed := now.Sub(reader.lastTime).Seconds()
	speed := int64(0)
	if elapsed > 0 {
		speed = int64(float64(reader.transferred-reader.lastBytes) / elapsed)
	}
	if speed < 0 {
		speed = 0
	}
	reader.lastBytes = reader.transferred
	reader.lastTime = now
	reader.onProgress(reader.transferred, speed)
	return count, err
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}
