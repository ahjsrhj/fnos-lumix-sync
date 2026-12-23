package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

func newPlaybackConsistencyCamera(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var sequence []string
	record := func(mode string) {
		mu.Lock()
		sequence = append(sequence, mode)
		mu.Unlock()
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/Server0/CDS_control" {
			fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>&lt;DIDL-Lite&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>0</NumberReturned><TotalMatches>0</TotalMatches></u:BrowseResponse></s:Body></s:Envelope>`)
			return
		}
		q := request.URL.Query()
		switch q.Get("mode") {
		case "camcmd":
			if q.Get("value") != "playmode" {
				t.Errorf("unexpected camcmd: %s", q.Get("value"))
			}
			record("playmode")
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			record("getstate")
			fmt.Fprint(response, "<camrply><result>ok</result><cammode>play</cammode></camrply>")
		case "get_content_info":
			record("get_content_info")
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>0</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected camera request: %s", request.URL.RawQuery)
		}
	}))
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sequence...)
	}
}

func cameraSessionForServer(t *testing.T, server *httptest.Server, io *lumixsync.CameraIO) cameraSession {
	t.Helper()
	host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return cameraSession{
		device: lumixsync.Device{
			Address:          host,
			ControlPort:      port,
			DLNAPort:         port,
			UDN:              "playback-consistency-camera",
			ContentDirectory: "/Server0/CDS_control",
		},
		token:    "session",
		io:       io,
		syncMode: "incremental",
	}
}

func TestTaskAndGallerySharePlaybackPreparationSequence(t *testing.T) {
	runTask := func(t *testing.T) []string {
		server, sequence := newPlaybackConsistencyCamera(t)
		defer server.Close()
		camera := cameraSessionForServer(t, server, lumixsync.NewCameraIO())
		progress, err := runCameraTask(context.Background(), Config{
			TargetDirectory:         t.TempDir(),
			SyncType:                "photos",
			AutoDisconnectAfterSync: false,
		}, camera, filepath.Join(t.TempDir(), "sync-state.json"), func(syncengine.Progress) {})
		if err != nil {
			t.Fatalf("runCameraTask failed: %v", err)
		}
		if progress.Discovered != 0 {
			t.Fatalf("unexpected discovered count: %+v", progress)
		}
		return sequence()
	}

	runGallery := func(t *testing.T) []string {
		server, sequence := newPlaybackConsistencyCamera(t)
		defer server.Close()
		runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		defer runtime.Close()
		runtime.camera = &cameraSession{
			device: cameraSessionForServer(t, server, nil).device,
			token:  "session",
			io:     runtime.cameraIO,
		}
		runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true}
		if _, err := runtime.BrowseGallery(context.Background(), "0", 0, 1, "asc", false); err != nil {
			t.Fatalf("BrowseGallery failed: %v", err)
		}
		return sequence()
	}

	taskSequence := runTask(t)
	gallerySequence := runGallery(t)
	want := []string{"playmode", "getstate", "get_content_info"}
	if !reflect.DeepEqual(taskSequence, want) {
		t.Fatalf("unexpected task playback sequence: got %v, want %v", taskSequence, want)
	}
	if !reflect.DeepEqual(gallerySequence, want) {
		t.Fatalf("unexpected gallery playback sequence: got %v, want %v", gallerySequence, want)
	}
	if strings.Join(taskSequence, ",") != strings.Join(gallerySequence, ",") {
		t.Fatalf("task and gallery playback paths diverged: task=%v gallery=%v", taskSequence, gallerySequence)
	}
}
