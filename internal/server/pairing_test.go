package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

func TestMonitorSkipsWhileCameraIOLeaseHeldDuringSync(t *testing.T) {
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
	client.SetCameraIO(runtime.cameraIO)

	runtime.mu.Lock()
	runtime.task.State = "running"
	runtime.mu.Unlock()
	_, release, err := runtime.cameraIO.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.monitorConnection(monitorCtx, runtime.pairRun, client, "session")
	}()
	time.Sleep(80 * time.Millisecond)
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("global monitor polled %d times while the media I/O lease was held", got)
	}
	release()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&calls) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	stopMonitor()
	<-done
	if atomic.LoadInt32(&calls) == 0 {
		t.Fatal("monitor did not resume keepalive in a non-stream task phase")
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

func TestMonitorQuietSuccessfulHeartbeatDoesNotFloodLogs(t *testing.T) {
	var calls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&calls, 1)
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.logs = lumixsync.NewLogHub(256)
	runtime.monitorInterval = 5 * time.Millisecond
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCameraIO(runtime.cameraIO)

	defaultBefore := lumixsync.DefaultLogHub().LastSeq()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.monitorConnection(ctx, runtime.pairRun, client, "session")
	}()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&calls) < 8 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if atomic.LoadInt32(&calls) < 8 {
		t.Fatal("monitor did not issue the normal keepalive cadence")
	}

	successLogs := 0
	for _, entry := range runtime.logs.Snapshot(0, 100) {
		if entry.Scope == "cam.cgi" {
			t.Fatalf("quiet keepalive leaked a cam.cgi trace entry: %+v", entry)
		}
		if entry.Message == "心跳连接正常" {
			successLogs++
		}
	}
	if successLogs > 1 {
		t.Fatalf("successful heartbeat logged %d times instead of at most once", successLogs)
	}
	for _, entry := range lumixsync.DefaultLogHub().Snapshot(defaultBefore, 100) {
		if entry.Scope == "cam.cgi" {
			t.Fatalf("quiet keepalive emitted a transport trace: %+v", entry)
		}
	}
}

func TestMonitorLogsCriticalFailureAndStopsNoise(t *testing.T) {
	var calls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&calls, 1)
		fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
	}))
	defer camera.Close()

	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	defer runtime.Close()
	runtime.logs = lumixsync.NewLogHub(256)
	runtime.monitorInterval = 5 * time.Millisecond
	runtime.camera = &cameraSession{device: lumixsync.Device{UDN: "camera-id"}, token: "session"}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runtime.monitorCancel = cancel
	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCameraIO(runtime.cameraIO)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.monitorConnection(ctx, runtime.pairRun, client, "session")
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("monitor did not stop after consecutive critical failures")
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("expected exactly 3 failed heartbeats, got %d", got)
	}
	time.Sleep(30 * time.Millisecond)
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("monitor kept polling after disconnect: %d calls", got)
	}

	status := runtime.PairingStatus()
	if !status.Paired || status.Connected {
		t.Fatalf("critical heartbeat did not mark the session disconnected: %+v", status)
	}
	runtime.mu.RLock()
	cameraSession := runtime.camera
	runtime.mu.RUnlock()
	if cameraSession != nil {
		t.Fatal("disconnected session was retained for reuse")
	}

	foundWarn := false
	foundError := false
	for _, entry := range runtime.logs.Snapshot(0, 100) {
		if entry.Message == "心跳失败" {
			foundWarn = entry.Level == "warn" &&
				strings.Contains(entry.Fields["error"], "err_critical") &&
				entry.Fields["result"] == "err_critical" &&
				entry.Fields["elapsed"] != ""
		}
		if entry.Message == "相机会话已断开（连续心跳失败）" {
			foundError = entry.Level == "error" && strings.Contains(entry.Fields["error"], "err_critical")
		}
	}
	if !foundWarn || !foundError {
		t.Fatalf("critical heartbeat failure was not fully logged: %+v", runtime.logs.Snapshot(0, 100))
	}
}

func TestStartPairingWaitsForOldMonitor(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.monitorStopWait = time.Second
	oldDone := make(chan struct{})
	runtime.monitorCancel = func() {}
	runtime.monitorDone = oldDone
	pairingStarted := make(chan struct{})
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		close(pairingStarted)
		return nil, errors.New("stop after observing pairing start")
	}
	returned := make(chan error, 1)
	go func() { returned <- runtime.StartPairing() }()
	select {
	case <-pairingStarted:
		t.Fatal("new pairing started before the previous monitor exited")
	case <-time.After(30 * time.Millisecond):
	}
	close(oldDone)
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("StartPairing did not return after the monitor stopped")
	}
	select {
	case <-pairingStarted:
	case <-time.After(time.Second):
		t.Fatal("pairing did not start after the monitor stopped")
	}
}

func TestStartPairingMonitorWaitIsBounded(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.monitorStopWait = 40 * time.Millisecond
	runtime.monitorCancel = func() {}
	runtime.monitorDone = make(chan struct{})
	pairingStarted := make(chan struct{})
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		close(pairingStarted)
		return nil, errors.New("stop after observing pairing start")
	}
	started := time.Now()
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < 30*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("unexpected monitor wait duration: %s", elapsed)
	}
	select {
	case <-pairingStarted:
	case <-time.After(time.Second):
		t.Fatal("pairing did not start after bounded monitor wait")
	}
}

type concurrencyTracker struct {
	active int32
	max    int32
}

func (tracker *concurrencyTracker) enter() func() {
	active := atomic.AddInt32(&tracker.active, 1)
	for {
		maxSeen := atomic.LoadInt32(&tracker.max)
		if active <= maxSeen || atomic.CompareAndSwapInt32(&tracker.max, maxSeen, active) {
			break
		}
	}
	return func() { atomic.AddInt32(&tracker.active, -1) }
}

func TestMonitorAndStartTaskSerializeCameraRequests(t *testing.T) {
	var tracker concurrencyTracker
	var getStateCalls, playmodeCalls, browseCalls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		leave := tracker.enter()
		defer leave()
		time.Sleep(12 * time.Millisecond)
		if request.URL.Path == "/Server0/CDS_control" {
			atomic.AddInt32(&browseCalls, 1)
			fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>&lt;DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/"&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches></u:BrowseResponse></s:Body></s:Envelope>`)
			return
		}
		switch request.URL.Query().Get("mode") {
		case "getstate":
			atomic.AddInt32(&getStateCalls, 1)
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "camcmd":
			atomic.AddInt32(&playmodeCalls, 1)
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "get_content_info":
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>0</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected camera request: %s", request.URL.String())
		}
	}))
	defer camera.Close()

	host, portText, _ := net.SplitHostPort(camera.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.config.TargetDirectory = t.TempDir()
	runtime.config.AutoDisconnectAfterSync = false
	runtime.monitorInterval = 2 * time.Millisecond
	runtime.camera = &cameraSession{
		device: lumixsync.Device{
			Address:          host,
			ControlPort:      port,
			DLNAPort:         port,
			UDN:              "serial-task-camera",
			ContentDirectory: "/Server0/CDS_control",
		},
		token: "session",
		io:    runtime.cameraIO,
	}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}

	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCameraIO(runtime.cameraIO)
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		runtime.monitorConnection(monitorCtx, runtime.pairRun, client, "session")
	}()

	if err := runtime.StartTaskForUser(context.Background(), GatewayUser{}, TaskOptions{}); err != nil {
		t.Fatal(err)
	}
	status := waitTask(t, runtime)
	stopMonitor()
	<-monitorDone
	if status.State != "completed" {
		t.Fatalf("task did not complete: %+v", status)
	}
	if got := atomic.LoadInt32(&tracker.max); got != 1 {
		t.Fatalf("monitor and task issued %d concurrent camera requests", got)
	}
	if atomic.LoadInt32(&getStateCalls) == 0 || atomic.LoadInt32(&playmodeCalls) == 0 || atomic.LoadInt32(&browseCalls) == 0 {
		t.Fatalf("expected heartbeat, playmode, and Browse traffic: state=%d play=%d browse=%d",
			atomic.LoadInt32(&getStateCalls), atomic.LoadInt32(&playmodeCalls), atomic.LoadInt32(&browseCalls))
	}
}

func TestMonitorAndGalleryOperationsSerializeCameraRequests(t *testing.T) {
	var tracker concurrencyTracker
	var getStateCalls, browseCalls, destroyCalls int32
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		leave := tracker.enter()
		defer leave()
		time.Sleep(12 * time.Millisecond)
		if request.URL.Path == "/cam.cgi" {
			mode := request.URL.Query().Get("mode")
			if mode == "getstate" {
				atomic.AddInt32(&getStateCalls, 1)
			}
			if mode == "get_content_info" {
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>1</total_content_number><current_position>0</current_position></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			return
		}
		if strings.Contains(request.Header.Get("SOAPAction"), "DestroyObject") {
			atomic.AddInt32(&destroyCalls, 1)
			fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:DestroyObjectResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"/></s:Body></s:Envelope>`)
			return
		}
		atomic.AddInt32(&browseCalls, 1)
		fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>&lt;DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns="urn:schemas-upnp-org:metadata-1-0/"&gt;&lt;item id="item-1"&gt;&lt;dc:title&gt;P1&lt;/dc:title&gt;&lt;/item&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></u:BrowseResponse></s:Body></s:Envelope>`)
	}))
	defer camera.Close()

	host, portText, _ := net.SplitHostPort(camera.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	runtime.monitorInterval = 2 * time.Millisecond
	runtime.camera = &cameraSession{
		device: lumixsync.Device{
			Address:          host,
			ControlPort:      port,
			DLNAPort:         port,
			UDN:              "serial-gallery-camera",
			ContentDirectory: "/Server0/CDS_control",
		},
		token: "session",
		io:    runtime.cameraIO,
	}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}

	client, err := lumixsync.NewClient(camera.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCameraIO(runtime.cameraIO)
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		runtime.monitorConnection(monitorCtx, runtime.pairRun, client, "session")
	}()

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		_, err := runtime.BrowseGallery(context.Background(), "0", 0, 10, "asc", false)
		errs <- err
	}()
	go func() {
		defer wait.Done()
		<-start
		_, err := runtime.DeleteGalleryItems(context.Background(), GatewayUser{}, GalleryDeleteRequest{
			ItemIDs: []string{"item-1"},
			Target:  "camera",
		})
		errs <- err
	}()
	close(start)
	wait.Wait()
	close(errs)
	time.Sleep(20 * time.Millisecond)
	stopMonitor()
	<-monitorDone
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&tracker.max); got != 1 {
		t.Fatalf("monitor and gallery issued %d concurrent camera requests", got)
	}
	if atomic.LoadInt32(&getStateCalls) == 0 || atomic.LoadInt32(&browseCalls) == 0 || atomic.LoadInt32(&destroyCalls) == 0 {
		t.Fatalf("expected heartbeat, Browse, and Destroy traffic: state=%d browse=%d destroy=%d",
			atomic.LoadInt32(&getStateCalls), atomic.LoadInt32(&browseCalls), atomic.LoadInt32(&destroyCalls))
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
