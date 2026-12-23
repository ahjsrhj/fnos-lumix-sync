package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	for _, path := range []string{"/", "/gallery", "/settings"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		body := response.Body.String()
		if response.Code != 200 || !strings.Contains(body, `<script type="module" src="/ui/app.js"></script>`) || !strings.Contains(body, `<link rel="stylesheet" href="/ui/main.css">`) || !strings.Contains(body, `<script src="/ui/vue.global.prod.js"></script>`) {
			t.Fatalf("%s: unexpected root page: %s", path, body)
		}
		if contentType := response.Header().Get("Content-Type"); contentType != "text/html; charset=utf-8" {
			t.Fatalf("%s: content type %q", path, contentType)
		}
	}
	for _, path := range []string{"/app/lumixsync", "/app/lumixsync/", "/app/lumixsync/gallery", "/app/lumixsync/connection", "/app/lumixsync/activity", "/app/lumixsync/logs", "/app/lumixsync/settings"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		body := response.Body.String()
		if response.Code != 200 || !strings.Contains(body, `<script type="module" src="/app/lumixsync/ui/app.js"></script>`) || !strings.Contains(body, `<link rel="stylesheet" href="/app/lumixsync/ui/main.css">`) || !strings.Contains(body, `<script src="/app/lumixsync/ui/vue.global.prod.js"></script>`) {
			t.Fatalf("%s: unexpected prefixed page: %s", path, body)
		}
		if contentType := response.Header().Get("Content-Type"); contentType != "text/html; charset=utf-8" {
			t.Fatalf("%s: content type %q", path, contentType)
		}
	}
	// When running behind fnOS Unix socket gateway with stripped prefix, defaultBasePath still scopes assets.
	socketHandler := HandlerWithBasePath("test-version", nil, "/app/lumixsync")
	for _, path := range []string{"/", "/gallery", "/app/lumixsync", "/app/lumixsync/"} {
		response := httptest.NewRecorder()
		socketHandler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		body := response.Body.String()
		if response.Code != 200 || !strings.Contains(body, `href="/app/lumixsync/ui/main.css"`) || !strings.Contains(body, `src="/app/lumixsync/ui/vue.global.prod.js"`) || !strings.Contains(body, `src="/app/lumixsync/ui/app.js"`) {
			t.Fatalf("socket %s: unexpected page: %s", path, body)
		}
	}
	// X-Forwarded-Prefix overrides the asset prefix (and rejects unsafe values).
	forwardedReq := httptest.NewRequest(http.MethodGet, "/", nil)
	forwardedReq.Header.Set("X-Forwarded-Prefix", "/custom/lumixsync/")
	forwardedResp := httptest.NewRecorder()
	handler.ServeHTTP(forwardedResp, forwardedReq)
	if !strings.Contains(forwardedResp.Body.String(), `href="/custom/lumixsync/ui/main.css"`) {
		t.Fatalf("forwarded prefix not applied: %s", forwardedResp.Body.String())
	}
	unsafeReq := httptest.NewRequest(http.MethodGet, "/", nil)
	unsafeReq.Header.Set("X-Forwarded-Prefix", `/"><script>alert(1)</script>`)
	unsafeResp := httptest.NewRecorder()
	handler.ServeHTTP(unsafeResp, unsafeReq)
	if !strings.Contains(unsafeResp.Body.String(), `href="/ui/main.css"`) {
		t.Fatalf("unsafe forwarded prefix was not ignored: %s", unsafeResp.Body.String())
	}
	for asset, contentType := range map[string]string{
		"/ui/app.js":                 "text/javascript; charset=utf-8",
		"/app/lumixsync/ui/main.css": "text/css; charset=utf-8",
		"/ui/views/board.js":         "text/javascript; charset=utf-8",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset, nil))
		if response.Code != 200 || response.Header().Get("Content-Type") != contentType || response.Body.Len() == 0 {
			t.Fatalf("%s: %d %q", asset, response.Code, response.Header().Get("Content-Type"))
		}
	}
	for _, missing := range []string{"/ui/missing.js", "/app/lumixsync/ui/../../server.go"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, missing, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", missing, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/ui/app.js", nil))
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("asset method: %d %q", response.Code, response.Header().Get("Allow"))
	}
	response = httptest.NewRecorder()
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
	request := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(`{"cameraAddress":"192.168.54.1","discoveryMethod":"manual","targetDirectory":"/volume1/photos","syncType":"photos-and-raw","concurrency":4}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("update config: %d %s", response.Code, response.Body.String())
	}
	var config Config
	// Concurrency is pinned server-side, so any requested value is forced back to 1.
	if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil || config.CameraAddress != "192.168.54.1" || config.Concurrency != 1 || !config.AutoDisconnectAfterSync {
		t.Fatalf("config response: %+v %v", config, err)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "/volume1/photos") || !strings.Contains(response.Body.String(), `"sensitiveDataIncluded":false`) {
		t.Fatalf("diagnostics leaked data: %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/app/lumixsync/api/config", bytes.NewBufferString(`{"discoveryMethod":"bogus"}`)))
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

func TestAutoDisconnectConfigDefaultsCompatibilityAndExplicitFalse(t *testing.T) {
	if !DefaultConfig().AutoDisconnectAfterSync {
		t.Fatal("auto disconnect must default to enabled")
	}

	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	legacy := `{"cameraAddress":"camera.local","discoveryMethod":"manual","targetDirectory":"","syncType":"photos","concurrency":1}`
	if err := os.WriteFile(configPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewRuntime("test", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !runtime.Config().AutoDisconnectAfterSync {
		t.Fatal("legacy config without autoDisconnectAfterSync did not default to enabled")
	}
	handler := HandlerWithRuntime("test", runtime)

	putConfig := func(body string) Config {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("PUT /api/config: %d %s", response.Code, response.Body.String())
		}
		var config Config
		if err := json.Unmarshal(response.Body.Bytes(), &config); err != nil {
			t.Fatal(err)
		}
		return config
	}

	// Older clients omit the new boolean. Decoding into the current config must
	// preserve the existing true value rather than zeroing it.
	config := putConfig(`{"cameraAddress":"camera.local","discoveryMethod":"manual","targetDirectory":"","syncType":"photos-and-raw","concurrency":1}`)
	if !config.AutoDisconnectAfterSync {
		t.Fatalf("omitted autoDisconnectAfterSync was reset to false: %+v", config)
	}

	config = putConfig(`{"cameraAddress":"camera.local","discoveryMethod":"manual","targetDirectory":"","syncType":"photos-and-raw","concurrency":1,"autoDisconnectAfterSync":false}`)
	if config.AutoDisconnectAfterSync {
		t.Fatalf("explicit false was ignored: %+v", config)
	}
	persisted, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(persisted), `"autoDisconnectAfterSync": false`) {
		t.Fatalf("explicit false was not persisted: %s", persisted)
	}

	// A later partial update that omits the boolean must preserve the explicit false.
	config = putConfig(`{"syncType":"photos"}`)
	if config.AutoDisconnectAfterSync || config.CameraAddress != "camera.local" {
		t.Fatalf("partial update did not merge current config: %+v", config)
	}
	reloaded, err := NewRuntime("test", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Config().AutoDisconnectAfterSync {
		t.Fatal("explicit false was lost after reload")
	}
}
