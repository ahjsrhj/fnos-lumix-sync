package syncengine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSource struct {
	items    []MediaItem
	payloads map[string][]byte
	failures map[string]int
	mu       sync.Mutex
	calls    map[string]int
}

func (source *fakeSource) ListMedia(context.Context, int) ([]MediaItem, error) {
	return append([]MediaItem(nil), source.items...), nil
}

func (source *fakeSource) OpenMedia(ctx context.Context, item MediaItem) (io.ReadCloser, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	source.calls[item.ImageID]++
	if source.failures[item.ImageID] > 0 {
		source.failures[item.ImageID]--
		return nil, errors.New("transient media failure")
	}
	payload, ok := source.payloads[item.ImageID]
	if !ok {
		return nil, errors.New("missing payload")
	}
	return io.NopCloser(bytes.NewReader(payload)), nil
}

func newEngineFixture(t *testing.T, items []MediaItem, payloads map[string][]byte) (*Engine, *Store, string, *fakeSource) {
	return newEngineFixtureWithConcurrency(t, items, payloads, 2)
}

func newEngineFixtureWithConcurrency(t *testing.T, items []MediaItem, payloads map[string][]byte, concurrency int) (*Engine, *Store, string, *fakeSource) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := &fakeSource{items: items, payloads: payloads, calls: make(map[string]int)}
	engine, err := New(source, store, Config{CameraID: "camera-1", TargetDir: filepath.Join(root, "photos"), Concurrency: concurrency, MaxAttempts: 2, RetryBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return engine, store, root, source
}

func requireItemFailure(t *testing.T, err error) *ItemFailure {
	t.Helper()
	var failure *ItemFailure
	if !errors.As(err, &failure) {
		t.Fatalf("expected item failure, got %v", err)
	}
	return failure
}

func TestSyncIsIdempotentAndPersistsState(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "one.jpg", Size: 3, DateWithMS: "2026-11-16 05:46:16.123"}}
	engine, store, root, source := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Completed != 1 || progress.Failed != 0 {
		t.Fatalf("first sync: %+v %v", progress, err)
	}
	progress, err = engine.Sync(context.Background())
	if err != nil || progress.Skipped != 1 || source.calls["one"] != 1 {
		t.Fatalf("second sync: %+v %v calls=%v", progress, err, source.calls)
	}
	records := store.List()
	if len(records) != 1 || records[0].Status != StatusCompleted {
		t.Fatalf("unexpected state: %+v", records)
	}
	if data, err := os.ReadFile(filepath.Join(root, "photos", "one.jpg")); err != nil || string(data) != "abc" {
		t.Fatalf("saved file: %q %v", data, err)
	}
	loaded, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil || len(loaded.List()) != 1 {
		t.Fatalf("reload state: %v", err)
	}
}

func TestSyncPreservesCameraModificationTime(t *testing.T) {
	items := []MediaItem{{
		ImageID:          "one",
		OriginalFileName: "one.jpg",
		Size:             3,
		DateWithMS:       "2026-06-19T16:48:51+127:127",
	}}
	engine, _, root, _ := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	if _, err := engine.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "photos", "one.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 6, 19, 16, 48, 51, 0, time.Local)
	if info.ModTime().Unix() != want.Unix() {
		t.Fatalf("modified time = %v, want %v", info.ModTime(), want)
	}
}

func TestSyncRepairsRecordedModificationTimeWithoutDownloadingAgain(t *testing.T) {
	items := []MediaItem{{
		ImageID:          "one",
		OriginalFileName: "one.jpg",
		Size:             3,
		DateWithMS:       "2026-06-19T16:48:51",
	}}
	engine, _, root, source := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	engine.config.Mode = ModeIncremental
	if _, err := engine.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "photos", "one.jpg")
	wrongTime := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(path, wrongTime, wrongTime); err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Discovered != 0 || source.calls["one"] != 1 {
		t.Fatalf("expected no-op incremental sync, got %+v calls=%v", progress, source.calls)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 6, 19, 16, 48, 51, 0, time.Local)
	if info.ModTime().Unix() != want.Unix() {
		t.Fatalf("modified time = %v, want %v", info.ModTime(), want)
	}
}

func TestParseMediaModifiedAt(t *testing.T) {
	local := func(year int, month time.Month, day, hour, minute, second, nanosecond int) time.Time {
		return time.Date(year, month, day, hour, minute, second, nanosecond, time.Local)
	}
	cases := []struct {
		raw  string
		want time.Time
	}{
		{"2026-11-16 05:46:16.123", local(2026, 11, 16, 5, 46, 16, 123000000)},
		{"2026-06-19T16:48:51", local(2026, 6, 19, 16, 48, 51, 0)},
		{"2026-06-19T16:48:51+127:127", local(2026, 6, 19, 16, 48, 51, 0)},
		{"2026-06-19 16:48:51.987+127:127", local(2026, 6, 19, 16, 48, 51, 987000000)},
	}
	for _, tc := range cases {
		got, ok := parseMediaModifiedAt(tc.raw)
		if !ok || !got.Equal(tc.want) {
			t.Fatalf("parse %q = %v, %v; want %v", tc.raw, got, ok, tc.want)
		}
	}
	for _, raw := range []string{"", "not-a-date", "2026-13-40T25:61:61"} {
		if got, ok := parseMediaModifiedAt(raw); ok {
			t.Fatalf("parse %q unexpectedly succeeded: %v", raw, got)
		}
	}
}

func TestSyncUsesConflictNameAndNeverOverwrites(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "same.jpg", Size: 3}, {ImageID: "two", OriginalFileName: "same.jpg", Size: 3}}
	engine, _, root, _ := newEngineFixture(t, items, map[string][]byte{"one": []byte("one"), "two": []byte("two")})
	if _, err := engine.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(root, "photos", "same.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(filepath.Join(root, "photos", "same (1).jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) == string(second) || string(first) != "one" && string(first) != "two" {
		t.Fatalf("conflict files: %q %q", first, second)
	}
}

func TestSyncRejectsUnsafeNameAndRecordsFailure(t *testing.T) {
	items := []MediaItem{{ImageID: "bad", OriginalFileName: "../escape.jpg", Size: 1}}
	engine, store, root, _ := newEngineFixture(t, items, map[string][]byte{"bad": []byte("x")})
	progress, err := engine.Sync(context.Background())
	failure := requireItemFailure(t, err)
	if failure.FileName != "../escape.jpg" || failure.Attempts != 0 || progress.Failed != 1 {
		t.Fatalf("unsafe sync: %+v %v", progress, err)
	}
	if _, err := os.Stat(filepath.Join(root, "escape.jpg")); !os.IsNotExist(err) {
		t.Fatalf("unsafe file escaped target: %v", err)
	}
	records := store.List()
	if len(records) != 1 || records[0].Status != StatusFailed {
		t.Fatalf("failure was not persisted: %+v", records)
	}
}

func TestSyncRejectsPartialPayloadAndLeavesNoPartFile(t *testing.T) {
	items := []MediaItem{{ImageID: "short", OriginalFileName: "short.jpg", Size: 5}}
	engine, store, root, source := newEngineFixture(t, items, map[string][]byte{"short": []byte("abc")})
	progress, err := engine.Sync(context.Background())
	failure := requireItemFailure(t, err)
	if failure.Attempts != 2 || progress.Failed != 1 || source.calls["short"] != 2 {
		t.Fatalf("partial sync: %+v %v calls=%v", progress, err, source.calls)
	}
	matches, err := filepath.Glob(filepath.Join(root, "photos", ".lumix-*.part"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("temporary files remain: %v %v", matches, err)
	}
	if records := store.List(); len(records) != 1 || records[0].LastError == "" {
		t.Fatalf("failure details missing: %+v", records)
	}
}

func TestSyncRetriesCurrentItemOnceThenStops(t *testing.T) {
	items := []MediaItem{
		{ImageID: "bad", OriginalFileName: "bad.jpg", Size: 5},
		{ImageID: "next", OriginalFileName: "next.jpg", Size: 3},
	}
	engine, _, root, source := newEngineFixtureWithConcurrency(t, items, map[string][]byte{
		"bad":  []byte("abc"),
		"next": []byte("ok!"),
	}, 1)
	progress, err := engine.Sync(context.Background())
	failure := requireItemFailure(t, err)
	if failure.FileName != "bad.jpg" || failure.Attempts != 2 {
		t.Fatalf("unexpected failure: %+v", failure)
	}
	if progress.Completed != 0 || progress.Failed != 1 || source.calls["bad"] != 2 || source.calls["next"] != 0 {
		t.Fatalf("sync did not stop after failed item: %+v calls=%v", progress, source.calls)
	}
	if _, err := os.Stat(filepath.Join(root, "photos", "next.jpg")); !os.IsNotExist(err) {
		t.Fatalf("next file was processed after failure: %v", err)
	}
}

func TestSyncRetriesCurrentItemAndContinuesAfterRecovery(t *testing.T) {
	items := []MediaItem{
		{ImageID: "one", OriginalFileName: "one.jpg", Size: 3},
		{ImageID: "two", OriginalFileName: "two.jpg", Size: 3},
	}
	engine, _, _, source := newEngineFixture(t, items, map[string][]byte{
		"one": []byte("one"),
		"two": []byte("two"),
	})
	var sawRetrying bool
	engine.config.OnProgress = func(progress Progress) {
		if progress.Current != nil && progress.Current.FileName == "one.jpg" && progress.Current.State == FileStateRetrying {
			sawRetrying = true
		}
	}
	source.failures = map[string]int{"one": 1}
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Completed != 2 || progress.Failed != 0 {
		t.Fatalf("retry recovery failed: %+v %v", progress, err)
	}
	if source.calls["one"] != 2 || source.calls["two"] != 1 {
		t.Fatalf("unexpected retry calls: %v", source.calls)
	}
	if !sawRetrying {
		t.Fatal("retrying state was not reported")
	}
}

func TestSyncReportsCurrentFileSpeedAndCompletionEvent(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "one.jpg", Size: 3}}
	engine, _, _, _ := newEngineFixtureWithConcurrency(t, items, map[string][]byte{"one": []byte("abc")}, 1)
	var current FileProgress
	var event FileProgress
	engine.config.OnProgress = func(progress Progress) {
		if progress.Current != nil {
			current = *progress.Current
		}
		if progress.Event != nil {
			event = *progress.Event
		}
	}
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Completed != 1 {
		t.Fatalf("sync failed: %+v %v", progress, err)
	}
	if current.FileName != "one.jpg" || current.State != FileStateRunning || current.Size != 3 || current.Transferred != 3 {
		t.Fatalf("current file progress missing: %+v", current)
	}
	if event.FileName != "one.jpg" || event.State != FileStateCompleted || event.Index != 1 || event.Total != 1 || event.Transferred != 3 || event.Speed <= 0 {
		t.Fatalf("completion event missing: %+v", event)
	}
}

func TestStoreRejectsCorruptState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(path); err == nil {
		t.Fatal("expected corrupt state error")
	}
}

func TestSafeFileName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x.jpg", `dir\\x.jpg`, "x\x00.jpg"} {
		if _, err := safeFileName(name); err == nil {
			t.Fatalf("expected unsafe name to fail: %q", name)
		}
	}
	if got, err := safeFileName("photo.JPG"); err != nil || got != "photo.JPG" {
		t.Fatalf("safe name: %q %v", got, err)
	}
}

type failingCloseReader struct{ io.Reader }

func (failingCloseReader) Close() error { return errors.New("close failed") }

func TestStreamFailureNeverPublishesFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "photo.jpg")
	if err := writeAtomically(context.Background(), target, failingCloseReader{strings.NewReader("image")}, 5); err == nil {
		t.Fatal("expected close error")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("published failed download: %v", err)
	}
	parts, err := filepath.Glob(filepath.Join(root, ".lumix-*.part"))
	if err != nil || len(parts) != 0 {
		t.Fatalf("temporary file retained: %v %v", parts, err)
	}
}

func TestCancelledStreamNeverPublishesFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "photo.jpg")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeAtomically(ctx, target, io.NopCloser(strings.NewReader("image")), 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("published cancelled download: %v", err)
	}
}

func TestUnknownSizeCannotProveFileMatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, []byte("photo"), 0600); err != nil {
		t.Fatal(err)
	}
	if fileMatches(path, 0) || fileMatches(path, -1) {
		t.Fatal("unknown length incorrectly treated as verified")
	}
}

func TestSyncChangingTargetDownloadsToNewDirectory(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "one.jpg", Size: 3}}
	engine, store, root, source := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	if progress, err := engine.Sync(context.Background()); err != nil || progress.Completed != 1 {
		t.Fatalf("first sync: %+v %v", progress, err)
	}
	newTarget := filepath.Join(root, "new-photos")
	engine, err := New(source, store, Config{CameraID: engine.config.CameraID, TargetDir: newTarget})
	if err != nil {
		t.Fatal(err)
	}
	if progress, err := engine.Sync(context.Background()); err != nil || progress.Completed != 1 {
		t.Fatalf("new target sync: %+v %v", progress, err)
	}
	if data, err := os.ReadFile(filepath.Join(newTarget, "one.jpg")); err != nil || string(data) != "abc" {
		t.Fatalf("new target file: %q %v", data, err)
	}
}

func TestSyncPreservesModifiedRecordedFile(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "one.jpg", Size: 3}}
	engine, _, root, _ := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	if _, err := engine.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "photos", "one.jpg")
	if err := os.WriteFile(path, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if progress, err := engine.Sync(context.Background()); err != nil || progress.Completed != 1 {
		t.Fatalf("retry sync: %+v %v", progress, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "modified" {
		t.Fatalf("modified file overwritten: %q", data)
	}
	if data, err := os.ReadFile(filepath.Join(root, "photos", "one (1).jpg")); err != nil || string(data) != "abc" {
		t.Fatalf("replacement file: %q %v", data, err)
	}
}

func TestStoreSaveFailureRollsBackMemory(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	store := &Store{path: filepath.Join(blocker, "state"), items: map[string]ItemRecord{"existing": {Key: "existing", Status: StatusCompleted}}}
	if err := store.Put(ItemRecord{Key: "existing", Status: StatusFailed}); err == nil {
		t.Fatal("expected save failure")
	}
	if record, _ := store.Get("existing"); record.Status != StatusCompleted {
		t.Fatal("failed save changed existing record")
	}
	if err := store.Put(ItemRecord{Key: "new"}); err == nil {
		t.Fatal("expected save failure")
	}
	if _, exists := store.Get("new"); exists {
		t.Fatal("failed save added a record")
	}
}

func TestSyncDoesNotTreatSymlinkAsDownloadedFile(t *testing.T) {
	items := []MediaItem{{ImageID: "one", OriginalFileName: "one.jpg", Size: 3}}
	engine, _, root, _ := newEngineFixture(t, items, map[string][]byte{"one": []byte("abc")})
	if _, err := engine.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "photos", "one.jpg")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
		t.Fatal(err)
	}
	if progress, err := engine.Sync(context.Background()); err != nil || progress.Completed != 1 {
		t.Fatalf("sync with symlink: %+v %v", progress, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "photos", "one (1).jpg")); err != nil || string(data) != "abc" {
		t.Fatalf("replacement file: %q %v", data, err)
	}
}

func TestFullSyncSkipsExistingLocalFilesAndDownloadsMissing(t *testing.T) {
	items := []MediaItem{
		{ImageID: "p1", OriginalFileName: "P1000001.JPG", Size: 4},
		{ImageID: "p2", OriginalFileName: "P1000002.JPG", Size: 4},
		{ImageID: "p3", OriginalFileName: "P1000003.JPG", Size: 4},
		{ImageID: "p4", OriginalFileName: "P1000004.JPG", Size: 4},
	}
	payloads := map[string][]byte{
		"p1": []byte("img1"),
		"p2": []byte("img2"),
		"p3": []byte("img3"),
		"p4": []byte("img4"),
	}
	root := t.TempDir()
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	// p1 exists locally (manually copied, not in state store).
	if err := os.WriteFile(filepath.Join(targetDir, "P1000001.JPG"), []byte("img1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// p3 exists locally and is recorded in state store; p2 is recorded in state store but deleted from disk.
	if err := os.WriteFile(filepath.Join(targetDir, "P1000003.JPG"), []byte("img3"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, it := range []MediaItem{items[1], items[2]} {
		if err := store.Put(ItemRecord{
			Key:              DeduplicationKey("camera-1", it),
			CameraID:         "camera-1",
			ImageID:          it.ImageID,
			OriginalFileName: it.OriginalFileName,
			Size:             it.Size,
			TargetPath:       filepath.Join(targetDir, it.OriginalFileName),
			Status:           StatusCompleted,
			CompletedAt:      &now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	source := &fakeSource{items: items, payloads: payloads, calls: make(map[string]int)}
	engine, err := New(source, store, Config{
		CameraID:  "camera-1",
		TargetDir: targetDir,
		Mode:      ModeFull,
	})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Discovered != 4 || progress.Completed != 2 || progress.Skipped != 2 || progress.Failed != 0 {
		t.Fatalf("unexpected full sync progress: %+v", progress)
	}
	if source.calls["p1"] != 0 || source.calls["p3"] != 0 || source.calls["p2"] != 1 || source.calls["p4"] != 1 {
		t.Fatalf("unexpected download calls: %+v", source.calls)
	}
	// Must not create duplicate conflict files for already existing photos.
	if _, err := os.Stat(filepath.Join(targetDir, "P1000001 (1).JPG")); !os.IsNotExist(err) {
		t.Fatalf("unexpected duplicate for p1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "P1000003 (1).JPG")); !os.IsNotExist(err) {
		t.Fatalf("unexpected duplicate for p3: %v", err)
	}
	for _, tc := range []struct{ name, want string }{
		{"P1000002.JPG", "img2"},
		{"P1000004.JPG", "img4"},
	} {
		data, err := os.ReadFile(filepath.Join(targetDir, tc.name))
		if err != nil || string(data) != tc.want {
			t.Fatalf("missing downloaded file %s: %q %v", tc.name, data, err)
		}
	}
}

func TestIncrementalSyncLocatesLatestLocalAndDownloadsAfter(t *testing.T) {
	items := []MediaItem{
		{ImageID: "p1", OriginalFileName: "P1000001.JPG", Size: 4},
		{ImageID: "p2", OriginalFileName: "P1000002.JPG", Size: 4},
		{ImageID: "p3", OriginalFileName: "P1000003.JPG", Size: 4},
		{ImageID: "p4", OriginalFileName: "P1000004.JPG", Size: 4},
		{ImageID: "p5", OriginalFileName: "P1000005.JPG", Size: 4},
	}
	payloads := map[string][]byte{
		"p1": []byte("img1"),
		"p2": []byte("img2"),
		"p3": []byte("img3"),
		"p4": []byte("img4"),
		"p5": []byte("img5"),
	}
	root := t.TempDir()
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	// Local has p1 and p3 (p2 was deleted locally; p3 is the latest local photo).
	if err := os.WriteFile(filepath.Join(targetDir, "P1000001.JPG"), []byte("img1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "P1000003.JPG"), []byte("img3"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := &fakeSource{items: items, payloads: payloads, calls: make(map[string]int)}
	engine, err := New(source, store, Config{
		CameraID:  "camera-1",
		TargetDir: targetDir,
		Mode:      ModeIncremental,
	})
	if err != nil {
		t.Fatal(err)
	}

	progress, err := engine.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Discovered != 2 || progress.Completed != 2 || progress.Skipped != 0 || progress.Failed != 0 {
		t.Fatalf("unexpected incremental progress: %+v", progress)
	}
	// Only p4 and p5 should be downloaded; deleted p2 must NOT be re-downloaded.
	if source.calls["p2"] != 0 || source.calls["p3"] != 0 || source.calls["p4"] != 1 || source.calls["p5"] != 1 {
		t.Fatalf("unexpected incremental calls: %+v", source.calls)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "P1000002.JPG")); !os.IsNotExist(err) {
		t.Fatalf("incremental sync should not resurrect deleted older photo p2")
	}

	// Second incremental sync when already up to date downloads nothing.
	progress, err = engine.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Discovered != 0 || progress.Completed != 0 || progress.Skipped != 0 || progress.Failed != 0 {
		t.Fatalf("expected no-op second incremental sync, got %+v", progress)
	}
}

func TestIncrementalSyncDownloadsAllWhenLocalEmpty(t *testing.T) {
	items := []MediaItem{
		{ImageID: "p1", OriginalFileName: "P1000001.JPG", Size: 4},
		{ImageID: "p2", OriginalFileName: "P1000002.JPG", Size: 4},
	}
	payloads := map[string][]byte{"p1": []byte("img1"), "p2": []byte("img2")}
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := &fakeSource{items: items, payloads: payloads, calls: make(map[string]int)}
	engine, err := New(source, store, Config{
		CameraID:  "camera-1",
		TargetDir: filepath.Join(root, "photos"),
		Mode:      ModeIncremental,
	})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Discovered != 2 || progress.Completed != 2 {
		t.Fatalf("unexpected initial incremental progress: %+v %v", progress, err)
	}
}

func TestStoreDeletePersistsRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.json")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ItemRecord{Key: "k1", CameraID: "cam", OriginalFileName: "A.JPG", Size: 10, Status: StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ItemRecord{Key: "k2", CameraID: "cam", OriginalFileName: "B.JPG", Size: 20, Status: StatusCompleted}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("k1", "nonexistent"); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if _, ok := store.Get("k1"); ok {
		t.Fatal("expected k1 deleted")
	}
	if _, ok := store.Get("k2"); !ok {
		t.Fatal("expected k2 retained")
	}
	reloaded, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.List()) != 1 {
		t.Fatalf("expected 1 record after reload, got %d", len(reloaded.List()))
	}
}

func TestRetryDelayGrowsExponentiallyAndCaps(t *testing.T) {
	engine, err := New(&fakeSource{}, nil, Config{CameraID: "cam", TargetDir: "/tmp", RetryBackoff: time.Second})
	if err == nil {
		t.Fatal("expected error for nil store")
	}
	_ = engine
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	engine, err = New(&fakeSource{}, store, Config{CameraID: "cam", TargetDir: filepath.Join(root, "photos"), RetryBackoff: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.retryDelay(1); got != time.Second {
		t.Fatalf("attempt 1: got %v want 1s", got)
	}
	if got := engine.retryDelay(2); got != 2*time.Second {
		t.Fatalf("attempt 2: got %v want 2s", got)
	}
	if got := engine.retryDelay(3); got != 4*time.Second {
		t.Fatalf("attempt 3: got %v want 4s", got)
	}
	if got := engine.retryDelay(4); got != 8*time.Second {
		t.Fatalf("attempt 4: got %v want 8s", got)
	}
	// Must never exceed the 30s ceiling, no matter how many attempts are configured.
	if got := engine.retryDelay(20); got != 30*time.Second {
		t.Fatalf("attempt 20: got %v want 30s cap", got)
	}
	if got := engine.retryDelay(0); got != time.Second {
		t.Fatalf("attempt 0 should clamp to first delay, got %v", got)
	}
}

func TestRetryDelayDefaultsWhenUnset(t *testing.T) {
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	engine, err := New(&fakeSource{}, store, Config{CameraID: "cam", TargetDir: filepath.Join(root, "photos")})
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.retryDelay(1); got != 250*time.Millisecond {
		t.Fatalf("default first delay: got %v want 250ms", got)
	}
	if got := engine.retryDelay(2); got != 500*time.Millisecond {
		t.Fatalf("default second delay: got %v want 500ms", got)
	}
}
