package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	handler := Handler("test-version")
	for _, path := range []string{"/health", "/app/lumixsync/health"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		var result map[string]string
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result["status"] != "ok" || result["version"] != "test-version" {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/", "/app/lumixsync", "/app/lumixsync/"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != 200 || !strings.Contains(response.Body.String(), "照片同步功能开发中") {
			t.Fatalf("%s: unexpected page", path)
		}
		for _, element := range []string{`id="target"`, `id="sync-type"`, `id="start-task"`, `id="cancel-task"`, "尚未经过相机实机验证"} {
			if !strings.Contains(response.Body.String(), element) {
				t.Fatalf("%s: missing %s", path, element)
			}
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/health", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatal(response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/unknown", nil))
	if response.Code != http.StatusNotFound {
		t.Fatal(response.Code)
	}
}

func TestPairingIdleAndRejectsUntrustedPost(t *testing.T) {
	handler := Handler("test-version")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/pairing", nil))
	var status struct {
		State     string `json:"state"`
		Paired    bool   `json:"paired"`
		Connected bool   `json:"connected"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || response.Code != http.StatusOK || status.State != "idle" || status.Paired || status.Connected {
		t.Fatalf("unexpected pairing status: %s", response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/pairing", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("pairing must reject untrusted requests: %d", response.Code)
	}
}

func TestConfigAndDiagnostics(t *testing.T) {
	runtime, err := NewRuntime("test-version", t.TempDir()+"/config.json")
	if err != nil {
		t.Fatal(err)
	}
	handler := HandlerWithRuntime("test-version", runtime)
	request := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(`{"cameraAddress":"192.168.54.1","discoveryMethod":"manual","targetDirectory":"/volume1/photos","syncType":"photos-and-raw","concurrency":2}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("update config: %d %s", response.Code, response.Body.String())
	}
	var config Config
	if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil || config.CameraAddress != "192.168.54.1" || config.Concurrency != 2 {
		t.Fatalf("config response: %+v %v", config, err)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "/volume1/photos") || !strings.Contains(response.Body.String(), `"sensitiveDataIncluded":false`) {
		t.Fatalf("diagnostics leaked data: %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/app/lumixsync/api/config", bytes.NewBufferString(`{"concurrency":99}`)))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid config status: %d", response.Code)
	}
}

func TestRuntimeConfigPersistsAndRejectsCredentials(t *testing.T) {
	path := t.TempDir() + "/config.json"
	runtime, err := NewRuntime("v", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.UpdateConfig(Config{CameraAddress: "https://user:password@camera.local", DiscoveryMethod: "manual", SyncType: "photos", Concurrency: 1}); err == nil {
		t.Fatal("expected credentials to be rejected")
	}
	if err := runtime.UpdateConfig(Config{CameraAddress: "camera.local", DiscoveryMethod: "manual", SyncType: "photos", Concurrency: 1}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewRuntime("v", path)
	if err != nil || reloaded.Config().CameraAddress != "camera.local" {
		t.Fatalf("reload config: %+v %v", reloaded.Config(), err)
	}
}
