package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
)

func TestClientIDPersistsPrivately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	first, _ := NewRuntime("test", path)
	id, err := first.clientID()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := NewRuntime("test", path)
	stored, err := second.clientID()
	if err != nil || stored != id {
		t.Fatalf("identity was not retained: %v", err)
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(path), "client-id"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("identity permissions: %v %v", info, err)
	}
}

func TestPairingWorkflow(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			fmt.Fprint(response, "ok,12345678")
		case "req_acc_e":
			fmt.Fprint(response, "ok,private-session")
		default:
			if request.Header.Get("X-SESSION_ID") != "private-session" {
				t.Error("session missing")
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer camera.Close()
	runtime, _ := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	runtime.discover = func(context.Context) ([]lumixsync.Device, error) {
		return []lumixsync.Device{{Address: strings.TrimPrefix(camera.URL, "http://"), Model: "DC-S9"}}, nil
	}
	if err := runtime.StartPairing(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status := runtime.PairingStatus()
		if status.State == "paired" {
			if !status.Paired || status.Connected || strings.Contains(status.Message, "private-session") {
				t.Fatalf("invalid status: %+v", status)
			}
			return
		}
		if status.State == "error" {
			t.Fatalf("pairing failed: %+v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("pairing did not finish")
}

func TestCancelPairingPreventsStaleUpdates(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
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
