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

type Config struct {
	CameraID     string
	TargetDir    string
	PageSize     int
	Concurrency  int
	MaxAttempts  int
	RetryBackoff time.Duration
	OnProgress   func(Progress)
}

type Progress struct {
	Discovered int `json:"discovered"`
	Completed  int `json:"completed"`
	Skipped    int `json:"skipped"`
	Failed     int `json:"failed"`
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
	items, err := e.source.ListMedia(ctx, e.config.PageSize)
	if err != nil {
		return Progress{}, fmt.Errorf("discover gallery: %w", err)
	}
	unique := make(map[string]MediaItem, len(items))
	for _, item := range items {
		unique[DeduplicationKey(e.config.CameraID, item)] = item
	}
	items = items[:0]
	for _, item := range unique {
		items = append(items, item)
	}
	progress := Progress{Discovered: len(items)}
	if e.config.OnProgress != nil {
		e.config.OnProgress(progress)
	}
	jobs := make(chan MediaItem)
	var mu sync.Mutex
	var firstErr error
	var workers sync.WaitGroup
	for index := 0; index < e.config.Concurrency; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for item := range jobs {
				result := e.syncItem(ctx, item)
				mu.Lock()
				switch result {
				case syncCompleted:
					progress.Completed++
				case syncSkipped:
					progress.Skipped++
				case syncFailed:
					progress.Failed++
				}
				if e.config.OnProgress != nil {
					e.config.OnProgress(progress)
				}
				mu.Unlock()
			}
		}()
	}
	for _, item := range items {
		select {
		case jobs <- item:
		case <-ctx.Done():
			firstErr = ctx.Err()
			break
		}
		if firstErr != nil {
			break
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

type syncResult int

const (
	syncCompleted syncResult = iota
	syncSkipped
	syncFailed
)

func (e *Engine) syncItem(ctx context.Context, item MediaItem) syncResult {
	key := DeduplicationKey(e.config.CameraID, item)
	now := time.Now().UTC()
	record, exists := e.store.Get(key)
	if exists && record.Status == StatusCompleted && isWithin(e.config.TargetDir, record.TargetPath) && fileMatches(record.TargetPath, item.Size) {
		return syncSkipped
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
		return syncFailed
	}
	record.TargetPath = path
	if err := e.store.Put(record); err != nil {
		e.releasePath(record.TargetPath)
		return syncFailed
	}

	for attempt := 1; attempt <= e.config.MaxAttempts; attempt++ {
		record.Attempts++
		record.UpdatedAt = time.Now().UTC()
		_ = e.store.Put(record)
		var stream io.ReadCloser
		stream, err = e.source.OpenMedia(ctx, item)
		if err == nil {
			if stream == nil {
				err = errors.New("empty media stream")
			} else {
				err = writeAtomically(ctx, record.TargetPath, stream, item.Size)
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
			return syncFailed
		}
		select {
		case <-ctx.Done():
			record.Status = StatusFailed
			record.UpdatedAt = time.Now().UTC()
			_ = e.store.Put(record)
			e.releasePath(record.TargetPath)
			return syncFailed
		case <-time.After(e.config.RetryBackoff):
		}
	}
	completed := time.Now().UTC()
	record.Status = StatusCompleted
	record.LastError = ""
	record.CompletedAt = &completed
	record.UpdatedAt = completed
	if err := e.store.Put(record); err != nil {
		e.releasePath(record.TargetPath)
		return syncFailed
	}
	e.releasePath(record.TargetPath)
	return syncCompleted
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
	if err := os.Link(temporaryName, path); err != nil {
		return fmt.Errorf("place media file without overwrite: %w", err)
	}
	return nil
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
