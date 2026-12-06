package server

import (
	"context"
	"errors"
	"fmt"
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
	restoreCameraSession(t, runtime)
	return runtime
}

// restoreCameraSession re-pairs the fixture camera. A finished sync releases the
// session, so any test that starts a second task has to pair again first.
func restoreCameraSession(t *testing.T, runtime *Runtime) {
	t.Helper()
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.camera = &cameraSession{device: lumixsync.Device{Address: "192.168.1.2", UDN: "camera-id"}, token: "secret-token"}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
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
	restoreCameraSession(t, runtime)
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status = waitTask(t, runtime)
	if status.State != "failed" || strings.Contains(status.LastError, "secret") || strings.Contains(status.LastError, "http") {
		t.Fatalf("unsafe task error: %+v", status)
	}
}

func TestFinishedSyncReleasesCameraSession(t *testing.T) {
	runtime := taskFixture(t)
	monitorStopped := make(chan struct{})
	runtime.monitorCancel = func() { close(monitorStopped) }
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		return syncengine.Progress{Discovered: 1, Completed: 1}, nil
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	if status.State != "completed" {
		t.Fatalf("unexpected task state: %+v", status)
	}
	pairing := runtime.PairingStatus()
	if pairing.Paired || pairing.Connected || pairing.State != "idle" {
		t.Fatalf("camera session was not released after the sync finished: %+v", pairing)
	}
	runtime.mu.RLock()
	camera := runtime.camera
	runtime.mu.RUnlock()
	if camera != nil {
		t.Fatal("camera session survived the finished sync")
	}
	select {
	case <-monitorStopped:
	case <-time.After(time.Second):
		t.Fatal("keep-alive monitor was not stopped")
	}
	if err := runtime.StartTask(); err == nil {
		t.Fatal("a new sync started without re-pairing the camera")
	}
}

func TestCancelledSyncAlsoReleasesCameraSession(t *testing.T) {
	runtime := taskFixture(t)
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		<-ctx.Done()
		return syncengine.Progress{}, ctx.Err()
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	if !runtime.CancelTask() {
		t.Fatal("cancel was rejected")
	}
	waitTask(t, runtime)
	if pairing := runtime.PairingStatus(); pairing.Paired || pairing.Connected {
		t.Fatalf("camera session was kept after a cancelled sync: %+v", pairing)
	}
}

func TestTaskStatusTracksCurrentFileAndEvents(t *testing.T) {
	runtime := taskFixture(t)
	currentReady := make(chan struct{})
	eventReady := make(chan struct{})
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		update(syncengine.Progress{
			Discovered: 2,
			Current: &syncengine.FileProgress{
				FileName:    "P1000001.JPG",
				State:       syncengine.FileStateRunning,
				Index:       1,
				Total:       2,
				Size:        1024,
				Transferred: 512,
				Speed:       2048,
			},
		})
		close(currentReady)
		<-eventReady
		update(syncengine.Progress{
			Discovered: 2,
			Completed:  1,
			Event: &syncengine.FileProgress{
				FileName:    "P1000001.JPG",
				State:       syncengine.FileStateCompleted,
				Index:       1,
				Total:       2,
				Size:        1024,
				Transferred: 1024,
			},
		})
		<-ctx.Done()
		return syncengine.Progress{Discovered: 2, Completed: 1}, ctx.Err()
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	<-currentReady
	status := runtime.Task()
	if status.Current == nil || status.Current.FileName != "P1000001.JPG" || status.Current.Transferred != 512 || status.Current.Speed != 2048 {
		t.Fatalf("current file was not exposed: %+v", status)
	}
	close(eventReady)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status = runtime.Task()
		if len(status.Files) == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if len(status.Files) != 1 || status.Files[0].State != syncengine.FileStateCompleted || status.Files[0].Transferred != 1024 {
		t.Fatalf("file event was not retained: %+v", status)
	}
	if !runtime.CancelTask() {
		t.Fatal("cancel failed")
	}
	status = waitTask(t, runtime)
	if status.State != "cancelled" || status.Current != nil || len(status.Files) != 1 {
		t.Fatalf("unexpected final task status: %+v", status)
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

func TestFriendlyTaskErrorExplainsUPnP701(t *testing.T) {
	message := friendlyTaskError(&lumixsync.UPnPError{HTTPStatus: 500, Code: 701, Description: "No such object"})
	if !strings.Contains(message, "图库目录") || !strings.Contains(message, "回放模式") {
		t.Fatalf("unhelpful UPnP 701 message: %s", message)
	}
}

func TestFriendlyTaskErrorExplainsStoppedFile(t *testing.T) {
	message := friendlyTaskError(&syncengine.ItemFailure{FileName: "P1000001.JPG", Attempts: 2})
	if !strings.Contains(message, "P1000001.JPG") || !strings.Contains(message, "2 次") || !strings.Contains(message, "停止") {
		t.Fatalf("unhelpful item failure message: %s", message)
	}
}

func TestFriendlyTaskErrorExplainsStalledCamera(t *testing.T) {
	message := friendlyTaskError(&syncengine.ItemFailure{FileName: "P1000002.JPG", Attempts: 2, Cause: lumixsync.ErrMediaStalled})
	if !strings.Contains(message, "P1000002.JPG") || !strings.Contains(message, "没有响应") || !strings.Contains(message, "重启相机") {
		t.Fatalf("unhelpful stalled camera message: %s", message)
	}
}

func TestFriendlyTaskErrorExplainsCameraConnectionReset(t *testing.T) {
	cause := errors.New("media request failed: read tcp: connection reset by peer")
	message := friendlyTaskError(&syncengine.ItemFailure{FileName: "P1000003.JPG", Attempts: 2, Cause: cause})
	if !strings.Contains(message, "P1000003.JPG") || !strings.Contains(message, "连接被重置") || !strings.Contains(message, "重启相机") {
		t.Fatalf("unhelpful connection reset message: %s", message)
	}
}

func TestWaitGalleryPublishedRetriesUntilTreeAppears(t *testing.T) {
	var browseCalls, playmodeCalls int
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/cam.cgi" {
			playmodeCalls++
			if strings.Contains(request.URL.RawQuery, "get_content_info") {
				fmt.Fprint(response, `<?xml version="1.0"?><camrply><result>ok</result><total_content_number>1</total_content_number><current_position>0</current_position></camrply>`)
				return
			}
			fmt.Fprint(response, `<?xml version="1.0"?><camrply><result>ok</result></camrply>`)
			return
		}
		browseCalls++
		if browseCalls < 3 {
			response.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>701</errorCode><errorDescription>No such object</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`)
			return
		}
		fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>&lt;DIDL-Lite&gt;&lt;item id="1"/&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></u:BrowseResponse></s:Body></s:Envelope>`)
	}))
	defer server.Close()
	cameraClient, err := lumixsync.NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	gallery, err := lumixsync.NewGalleryClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := waitGalleryPublished(context.Background(), cameraClient, gallery, "session"); err != nil {
		t.Fatalf("expected eventual success, got %v", err)
	}
	if browseCalls != 3 || playmodeCalls == 0 {
		t.Fatalf("unexpected retry behaviour: browse=%d playmode=%d", browseCalls, playmodeCalls)
	}
}
