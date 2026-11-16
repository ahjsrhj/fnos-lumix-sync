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
	payload, ok := source.payloads[item.ImageID]
	if !ok {
		return nil, errors.New("missing payload")
	}
	return io.NopCloser(bytes.NewReader(payload)), nil
}

func newEngineFixture(t *testing.T, items []MediaItem, payloads map[string][]byte) (*Engine, *Store, string, *fakeSource) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenStore(filepath.Join(root, "state", "sync.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := &fakeSource{items: items, payloads: payloads, calls: make(map[string]int)}
	engine, err := New(source, store, Config{CameraID: "camera-1", TargetDir: filepath.Join(root, "photos"), Concurrency: 2, MaxAttempts: 2, RetryBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return engine, store, root, source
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
	if err != nil || progress.Failed != 1 {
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
	if err != nil || progress.Failed != 1 || source.calls["short"] != 2 {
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
