package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// restoreCameraSession re-pairs the fixture camera. A successful sync releases
// the session by default, so any test that starts a second task has to pair
// again first.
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

func TestTaskExposesPlaybackPreparationPhase(t *testing.T) {
	runtime := taskFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		close(entered)
		<-release
		update(syncengine.Progress{Discovered: 1, Completed: 1})
		return syncengine.Progress{Discovered: 1, Completed: 1}, nil
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	<-entered
	if status := runtime.Task(); status.Phase == "" {
		t.Fatalf("playback preparation phase was not exposed: %+v", status)
	}
	close(release)
	if status := waitTask(t, runtime); status.State != "completed" || status.Phase != "" {
		t.Fatalf("phase was not cleared after discovery: %+v", status)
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
	if status.State != "completed" || !status.AutoDisconnected {
		t.Fatalf("unexpected task state: %+v", status)
	}
	encoded, err := json.Marshal(status)
	if err != nil || !strings.Contains(string(encoded), `"autoDisconnected":true`) {
		t.Fatalf("autoDisconnected marker missing from task JSON: %s %v", encoded, err)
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

func TestCompletedSyncKeepsCameraSessionWhenAutoDisconnectDisabled(t *testing.T) {
	runtime := taskFixture(t)
	runtime.config.AutoDisconnectAfterSync = false
	monitorStopped := make(chan struct{})
	runtime.monitorCancel = func() { close(monitorStopped) }
	runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		return syncengine.Progress{Discovered: 1, Completed: 1}, nil
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	if status.State != "completed" || status.AutoDisconnected {
		t.Fatalf("unexpected task state: %+v", status)
	}
	if pairing := runtime.PairingStatus(); !pairing.Paired || !pairing.Connected {
		t.Fatalf("camera session was released with auto-disconnect disabled: %+v", pairing)
	}
	runtime.mu.RLock()
	camera := runtime.camera
	monitorCancel := runtime.monitorCancel
	pairRun := runtime.pairRun
	runtime.mu.RUnlock()
	if camera == nil || monitorCancel == nil {
		t.Fatal("camera session or keep-alive monitor was discarded")
	}
	select {
	case <-monitorStopped:
		t.Fatal("keep-alive monitor was stopped with auto-disconnect disabled")
	default:
	}

	// A completed task must not prevent the retained monitor from issuing heartbeats.
	var heartbeats int32
	cameraServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&heartbeats, 1)
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer cameraServer.Close()
	client, err := lumixsync.NewClient(cameraServer.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime.monitorInterval = 5 * time.Millisecond
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	go func() {
		runtime.monitorConnection(monitorCtx, pairRun, client, "session")
		close(monitorDone)
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&heartbeats) == 0 {
		time.Sleep(time.Millisecond)
	}
	stopMonitor()
	<-monitorDone
	if atomic.LoadInt32(&heartbeats) == 0 {
		t.Fatal("retained keep-alive monitor did not issue heartbeats after completion")
	}
}

func TestUnfinishedSyncKeepsCameraSessionForRetry(t *testing.T) {
	for _, autoDisconnect := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled/auto=%t", autoDisconnect), func(t *testing.T) {
			runtime := taskFixture(t)
			runtime.config.AutoDisconnectAfterSync = autoDisconnect
			monitorStopped := make(chan struct{})
			runtime.monitorCancel = func() { close(monitorStopped) }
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
			status := waitTask(t, runtime)
			if status.State != "cancelled" || status.AutoDisconnected {
				t.Fatalf("unexpected cancelled task: %+v", status)
			}
			assertCameraSessionRetained(t, runtime, monitorStopped)
		})
		t.Run(fmt.Sprintf("failed/auto=%t", autoDisconnect), func(t *testing.T) {
			runtime := taskFixture(t)
			runtime.config.AutoDisconnectAfterSync = autoDisconnect
			monitorStopped := make(chan struct{})
			runtime.monitorCancel = func() { close(monitorStopped) }
			runtime.runTask = func(ctx context.Context, config Config, camera cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
				return syncengine.Progress{Failed: 1}, errors.New("camera transfer failed")
			}
			if err := runtime.StartTask(); err != nil {
				t.Fatal(err)
			}
			status := waitTask(t, runtime)
			if status.State != "failed" || status.AutoDisconnected || status.LastError == "" {
				t.Fatalf("unexpected failed task: %+v", status)
			}
			assertCameraSessionRetained(t, runtime, monitorStopped)
		})
	}
}

func assertCameraSessionRetained(t *testing.T, runtime *Runtime, monitorStopped <-chan struct{}) {
	t.Helper()
	pairing := runtime.PairingStatus()
	if !pairing.Paired || !pairing.Connected {
		t.Fatalf("unfinished sync released the camera session: %+v", pairing)
	}
	runtime.mu.RLock()
	camera := runtime.camera
	monitorCancel := runtime.monitorCancel
	runtime.mu.RUnlock()
	if camera == nil || monitorCancel == nil {
		t.Fatal("unfinished sync discarded the camera session or monitor")
	}
	select {
	case <-monitorStopped:
		t.Fatal("unfinished sync stopped the keep-alive monitor")
	default:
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

func TestStartTaskRejectsDisconnectedSession(t *testing.T) {
	runtime := taskFixture(t)
	runtime.pairing.Connected = false
	if err := runtime.StartTask(); err == nil {
		t.Fatal("disconnected camera session was reused")
	}
	if status := runtime.Task(); status.State != "idle" {
		t.Fatalf("disconnected task should not start: %+v", status)
	}
}

func TestTaskCriticalFailureInvalidatesSession(t *testing.T) {
	runtime := taskFixture(t)
	runtime.config.AutoDisconnectAfterSync = false
	monitorStopped := make(chan struct{}, 1)
	runtime.monitorCancel = func() {
		select {
		case monitorStopped <- struct{}{}:
		default:
		}
	}
	runtime.runTask = func(context.Context, Config, cameraSession, string, func(syncengine.Progress)) (syncengine.Progress, error) {
		return syncengine.Progress{Failed: 1}, errors.New("camera rejected playback mode: err_critical")
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	if status.State != "failed" || !strings.Contains(status.LastError, "err_critical") {
		t.Fatalf("critical task failure was not surfaced: %+v", status)
	}
	pairing := runtime.PairingStatus()
	if !pairing.Paired || pairing.Connected {
		t.Fatalf("critical failure left the dead session connected: %+v", pairing)
	}
	runtime.mu.RLock()
	camera := runtime.camera
	runtime.mu.RUnlock()
	if camera != nil {
		t.Fatal("critical failure retained a reusable camera session")
	}
	select {
	case <-monitorStopped:
	default:
		t.Fatal("critical failure did not stop the monitor")
	}
	if err := runtime.StartTask(); err == nil {
		t.Fatal("dead session was accepted by a second sync")
	}
}

func TestTaskWrappedConnectionResetInvalidatesSession(t *testing.T) {
	runtime := taskFixture(t)
	runtime.config.AutoDisconnectAfterSync = false
	runtime.runTask = func(context.Context, Config, cameraSession, string, func(syncengine.Progress)) (syncengine.Progress, error) {
		return syncengine.Progress{Failed: 1}, &syncengine.ItemFailure{
			FileName: "P1000001.JPG",
			Attempts: 2,
			Cause:    errors.New("media request failed: read tcp: connection reset by peer"),
		}
	}
	if err := runtime.StartTask(); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	if status.State != "failed" || !strings.Contains(status.LastError, "连接被重置") {
		t.Fatalf("wrapped reset failure was not surfaced: %+v", status)
	}
	if pairing := runtime.PairingStatus(); !pairing.Paired || pairing.Connected {
		t.Fatalf("wrapped reset failure left the session connected: %+v", pairing)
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
