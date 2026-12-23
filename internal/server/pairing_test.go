package server

import (
	"context"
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

func TestClientIDPersistsPrivately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	first, _ := NewRuntime("test", path)
	defer first.Close()
	id, err := first.clientID()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := NewRuntime("test", path)
	defer second.Close()
	stored, err := second.clientID()
	if err != nil || stored != id {
		t.Fatalf("identity was not retained: %v", err)
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(path), "client-id"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("identity permissions: %v %v", info, err)
	}
}

func TestPairingWorkflowReusesKeyAndMonitorsConnection(t *testing.T) {
	var keyCalls int32
	var pollCalls int32
	var online int32 = 1

	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			atomic.AddInt32(&keyCalls, 1)
			fmt.Fprint(response, "ok,12345678")
		case "req_acc_e":
			if got := request.URL.Query().Get("value2"); got != "0b395a74162f473f87a9cb71" {
				t.Errorf("unexpected encoded client name: %q", got)
			}
			n := atomic.AddInt32(&pollCalls, 1)
			switch n {
			case 1:
				fmt.Fprint(response, "ok_under_research_no_msg,")
			case 2:
				fmt.Fprint(response, "ok_under_research,Confirm,")
			default:
				fmt.Fprint(response, "ok,DC-S9,normal,0,private-session")
			}
		default:
			if request.Header.Get("X-SESSION_ID") != "private-session" {
				t.Error("session missing")
			}
			if atomic.LoadInt32(&online) == 0 {
				http.Error(response, "offline", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.pollInterval = 10 * time.Millisecond
	runtime.monitorInterval = 15 * time.Millisecond
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		return []lumixsync.Device{{Address: strings.TrimPrefix(camera.URL, "http://"), UDN: "s9-udn", Name: "DC-S9", Model: "DC-S9", Capability: "1"}}, nil
	}
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	paired := false
	for time.Now().Before(deadline) {
		status := runtime.PairingStatus()
		if status.State == "paired" {
			if !status.Paired || !status.Connected || status.Mode != "normal" || strings.Contains(status.Message, "private-session") {
				t.Fatalf("invalid status: %+v", status)
			}
			paired = true
			break
		}
		if status.State == "error" {
			t.Fatalf("pairing failed: %+v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !paired {
		t.Fatal("pairing did not finish")
	}
	// Must call req_acc_g only ONCE across ok_under_research_no_msg + ok_under_research + ok.
	if got := atomic.LoadInt32(&keyCalls); got != 1 {
		t.Fatalf("expected req_acc_g to be called once, got %d", got)
	}

	// Simulate camera going offline and verify keep-alive monitor marks Connected=false.
	atomic.StoreInt32(&online, 0)
	disconnectDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(disconnectDeadline) {
		status := runtime.PairingStatus()
		if status.Paired && !status.Connected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("connection monitor did not detect camera disconnect: %+v", runtime.PairingStatus())
}

func TestMonitorStandsDownDuringSync(t *testing.T) {
	var calls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&calls, 1)
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.monitorInterval = 10 * time.Millisecond
	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	runtime.mu.Lock()
	runtime.task.State = "running"
	runtime.mu.Unlock()
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	runtime.monitorConnection(checkCtx, runtime.pairRun, client, "session")
	checkCancel()
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("global monitor polled %d times during a transfer; the transfer keepalive owns the session", got)
	}
}

func TestMonitorTreatsCameraBusyAsFailure(t *testing.T) {
	var calls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&calls, 1)
		fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.monitorInterval = 10 * time.Millisecond
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	checkCtx, checkCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	runtime.monitorConnection(checkCtx, runtime.pairRun, client, "session")
	checkCancel()
	if got := atomic.LoadInt32(&calls); got == 0 {
		t.Fatal("busy camera was not polled")
	}
	if runtime.PairingStatus().Connected {
		t.Fatal("camera busy response was treated as a live session")
	}
}

func TestPairingManualAddressBypassesSSDP(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/Lumix/Server0/ddd":
			fmt.Fprint(response, `<root><device><manufacturer>Panasonic</manufacturer><modelName>DC-S9</modelName><friendlyName>S9-Direct</friendlyName><UDN>uuid:direct-s9</UDN><X_CamCapability>1</X_CamCapability></device></root>`)
		case "/cam.cgi":
			switch request.URL.Query().Get("type") {
			case "req_acc_g":
				fmt.Fprint(response, "ok,12345678")
			case "req_acc_e":
				if got := request.URL.Query().Get("value2"); got != "0b395a74162f473f87a9cb71" {
					t.Errorf("unexpected encoded client name: %q", got)
				}
				fmt.Fprint(response, "ok,S9-Direct,normal,0,direct-session")
			default:
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			}
		default:
			http.NotFound(response, request)
		}
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.monitorInterval = time.Hour
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		t.Fatal("SSDP discover should not run when manual cameraAddress is configured")
		return nil, nil
	}
	cfg := DefaultConfig()
	cfg.CameraAddress = strings.TrimPrefix(camera.URL, "http://")
	if err := runtime.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status := runtime.PairingStatus()
		if status.State == "paired" {
			if status.Camera != "DC-S9" || !status.Connected {
				t.Fatalf("unexpected manual pairing status: %+v", status)
			}
			return
		}
		if status.State == "error" {
			t.Fatalf("manual pairing failed: %+v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("manual pairing did not finish")
}

func TestCancelPairingSendsReqAccCan(t *testing.T) {
	awaiting := make(chan struct{})
	cancelled := make(chan string, 1)
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			fmt.Fprint(response, "ok,12345678")
		case "req_acc_e":
			select {
			case <-awaiting:
			default:
				close(awaiting)
			}
			fmt.Fprint(response, "ok_under_research,Confirm,")
		case "req_acc_can":
			select {
			case cancelled <- request.URL.Query().Get("value"):
			default:
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.pollInterval = 200 * time.Millisecond
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		return []lumixsync.Device{{Address: strings.TrimPrefix(camera.URL, "http://"), UDN: "s9", Model: "DC-S9", Capability: "1"}}, nil
	}
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-awaiting:
	case <-time.After(2 * time.Second):
		t.Fatal("did not enter awaiting_confirmation")
	}
	if !runtime.CancelPairing() {
		t.Fatal("cancel failed")
	}
	select {
	case value := <-cancelled:
		if value == "" {
			t.Fatal("req_acc_can had empty value")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected CancelPairing to send req_acc_can to camera")
	}
	if status := runtime.PairingStatus(); status.State != "idle" {
		t.Fatalf("expected idle after cancel: %+v", status)
	}
}

func TestCancelPairingPreventsStaleUpdates(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	started := make(chan struct{})
	runtime.discover = func(ctx context.Context) ([]lumixsync.Device, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	<-started
	if !runtime.CancelPairing() {
		t.Fatal("cancel failed")
	}
	time.Sleep(10 * time.Millisecond)
	if status := runtime.PairingStatus(); status.State != "idle" {
		t.Fatalf("stale status: %+v", status)
	}
}

func TestDisconnectCameraReleasesSession(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.monitorCancel = func() {}
	runtime.camera = &cameraSession{
		device: lumixsync.Device{Address: "192.168.1.2", UDN: "s9-udn"},
		token:  "session",
	}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true, Camera: "DC-S9"}
	run := runtime.pairRun

	if err := runtime.DisconnectCamera(); err != nil {
		t.Fatal(err)
	}
	status := runtime.PairingStatus()
	if status.Paired || status.Connected || status.State != "idle" {
		t.Fatalf("unexpected status after disconnect: %+v", status)
	}
	runtime.mu.RLock()
	camera, monitor, pairRun := runtime.camera, runtime.monitorCancel, runtime.pairRun
	runtime.mu.RUnlock()
	if camera != nil || monitor != nil || pairRun == run {
		t.Fatalf("session was not released: camera=%v monitor=%v run=%d", camera, monitor, pairRun)
	}
	if err := runtime.DisconnectCamera(); err == nil {
		t.Fatal("expected disconnect to fail when nothing is connected")
	}
}

func TestDisconnectCameraRejectedWhileTaskRunning(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.camera = &cameraSession{device: lumixsync.Device{UDN: "s9-udn"}, token: "session"}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
	runtime.task = TaskStatus{State: "running"}
	if err := runtime.DisconnectCamera(); err == nil {
		t.Fatal("expected disconnect to be rejected while syncing")
	}
	if !runtime.PairingStatus().Paired {
		t.Fatal("camera must stay paired when disconnect is rejected")
	}
}

func TestStartTaskImmediatelyAfterPairingCompletion(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			fmt.Fprint(response, "ok,12345678")
		case "req_acc_e":
			fmt.Fprint(response, "ok,DC-S9,normal,0,race-session")
		default:
			if request.Header.Get("X-SESSION_ID") != "race-session" {
				t.Error("pairing session was not attached to the immediate task request")
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer camera.Close()

	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.config.TargetDirectory = t.TempDir()
	runtime.config.AutoDisconnectAfterSync = false
	runtime.pollInterval = time.Millisecond
	runtime.monitorInterval = time.Hour
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		return []lumixsync.Device{{
			Address:    strings.TrimPrefix(camera.URL, "http://"),
			UDN:        "s9-udn",
			Name:       "DC-S9",
			Model:      "DC-S9",
			Capability: "1",
		}}, nil
	}
	started := make(chan struct{})
	runtime.runTask = func(ctx context.Context, config Config, session cameraSession, statePath string, update func(syncengine.Progress)) (syncengine.Progress, error) {
		close(started)
		return syncengine.Progress{}, nil
	}

	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status := runtime.PairingStatus()
		if status.Paired && status.Connected {
			if err := runtime.StartTask(); err != nil {
				t.Fatalf("task could not start immediately after pairing completed: %v", err)
			}
			break
		}
		if status.State == "error" {
			t.Fatalf("pairing failed: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("task did not start after pairing completed")
	}
	if status := waitTask(t, runtime); status.State != "completed" || status.AutoDisconnected {
		t.Fatalf("unexpected immediate task result: %+v", status)
	}
}
