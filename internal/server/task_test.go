package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

func taskFixture(t *testing.T) *Runtime {
	t.Helper()
	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime.config.TargetDirectory = t.TempDir()
	runtime.camera = &cameraSession{device: lumixsync.Device{Address: "192.168.1.2", UDN: "camera-id"}, token: "secret-token"}
	return runtime
}

func waitTask(t *testing.T, runtime *Runtime) TaskStatus {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status := runtime.Task()
		if status.State != "running" {
			return status
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("task did not finish")
	return TaskStatus{}
}

func TestTaskLifecycleAndRedaction(t *testing.T) {
	runtime := taskFixture(t)
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		update(syncengine.Progress{Discovered: 2, Completed: 1})
		return syncengine.Progress{Discovered: 2, Completed: 2}, nil
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	if status.State != "completed" || status.Completed != 2 || status.FinishedAt.IsZero() {
		t.Fatalf("invalid task status: %+v", status)
	}
	runtime.runTask = func(context.Context, Config, cameraSession, string, func(syncengine.Progress)) (syncengine.Progress, error) {
		return syncengine.Progress{}, errors.New("secret-token http://private/path")
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status = waitTask(t, runtime)
	if status.State != "failed" || strings.Contains(status.LastError, "secret") || strings.Contains(status.LastError, "http") {
		t.Fatalf("unsafe task error: %+v", status)
	}
}

func TestTaskCancelAndExclusivity(t *testing.T) {
	runtime := taskFixture(t)
	started := make(chan struct{})
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		close(started)
		<-ctx.Done()
		return syncengine.Progress{Completed: 1}, ctx.Err()
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	<-started
	if runtime.StartTask() == nil || runtime.StartPairing() == nil {
		t.Fatal("accepted concurrent operation")
	}
	if !runtime.CancelTask() {
		t.Fatal("cancel failed")
	}
	status := waitTask(t, runtime)
	if status.State != "cancelled" || status.Completed != 1 {
		t.Fatalf("invalid cancelled task: %+v", status)
	}
}

func TestTaskAPIRequiresHeaderAndSession(t *testing.T) {
	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	handler := HandlerWithRuntime("test", runtime)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/task?action=start", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("unsafe request status: %d", response.Code)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/task?action=start", nil)
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("missing session status: %d", response.Code)
	}
}

func TestTaskAPIStartAccepted(t *testing.T) {
	runtime := taskFixture(t)
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		<-ctx.Done()
		return syncengine.Progress{}, ctx.Err()
	}
	handler := HandlerWithRuntime("test", runtime)
	request := httptest.NewRequest(http.MethodPost, "/api/task?action=start", nil)
	request.Header.Set("X-Requested-With", "XMLHttpRequest")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"state":"running"`) {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
	runtime.CancelTask()
	waitTask(t, runtime)
}

func TestFailedConfigSaveKeepsPreviousConfig(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	runtime.configPath = filepath.Join(blocker, "config.json")
	previous := runtime.Config()
	updated := previous
	updated.TargetDirectory = t.TempDir()
	if runtime.UpdateConfig(updated) == nil {
		t.Fatal("expected persistence failure")
	}
	if runtime.Config() != previous {
		t.Fatal("failed save changed active configuration")
	}
}
