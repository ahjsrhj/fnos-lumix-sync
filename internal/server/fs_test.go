package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fnos-lumix-sync/internal/lumixsync"
)

func startMockFnosOpenAPI(t *testing.T, handler func(reqName string, data map[string]any) (int, string, any)) string {
	t.Helper()
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "apiscope.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/trimapp" || r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			if r.Header.Get("Authorization") != "Bearer test-token-123" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200004, "msg": "Unauthorized"})
				return
			}
			var body struct {
				ReqID   string         `json:"reqId"`
				Req     string         `json:"req"`
				AppName string         `json:"appName"`
				Data    map[string]any `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.AppName != "lumixsync" {
				t.Errorf("unexpected appName %q", body.AppName)
			}
			code, msg, data := handler(body.Req, body.Data)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reqId": body.ReqID,
				"code":  code,
				"msg":   msg,
				"data":  data,
			})
		}),
	}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = listener.Close()
	})
	return sockPath
}

func TestFnosOpenAPIFilesystemFlow(t *testing.T) {
	rootBase := t.TempDir()
	sharedDir := filepath.Join(rootBase, "shared_photos")
	subVisible := filepath.Join(sharedDir, "2026")
	subHiddenACL := filepath.Join(sharedDir, "private")
	subReadOnly := filepath.Join(sharedDir, "readonly")
	outsideDir := filepath.Join(rootBase, "outside")
	for _, dir := range []string{sharedDir, subVisible, subHiddenACL, subReadOnly, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "photo.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}

	sockPath := startMockFnosOpenAPI(t, func(reqName string, data map[string]any) (int, string, any) {
		switch reqName {
		case "trim.file.getSharedAccessibleFolders":
			return 0, "", map[string]any{"paths": []string{sharedDir}}
		case "trim.file.getUserAccessibleFolders":
			return 0, "", map[string]any{"paths": []string{sharedDir}}
		case "trim.file.convertPath":
			rawPaths, _ := data["path"].([]any)
			var res []map[string]any
			for _, item := range rawPaths {
				p, _ := item.(string)
				semantic := strings.Replace(p, sharedDir, "存储空间1/admin 的文件/照片", 1)
				res = append(res, map[string]any{"path": p, "semanticPath": semantic})
			}
			return 0, "", map[string]any{"status": 0, "result": res}
		case "trim.file.checkUserACL":
			rawPaths, _ := data["path"].([]any)
			var res []fnosFileACL
			for _, item := range rawPaths {
				p, _ := item.(string)
				switch p {
				case subHiddenACL:
					res = append(res, fnosFileACL{Path: p, Readable: false, Writable: false})
				case subReadOnly:
					res = append(res, fnosFileACL{Path: p, Readable: true, Writable: false})
				default:
					res = append(res, fnosFileACL{Path: p, Readable: true, Writable: true, Deletable: true})
				}
			}
			return 0, "", res
		default:
			return 200005, "Not Found", nil
		}
	})

	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	client := newFnosOpenAPI(sockPath)
	client.envLookup = func(key string) string {
		switch key {
		case "TRIM_API_TOKEN":
			return "test-token-123"
		case "TRIM_APPNAME":
			return "lumixsync"
		default:
			return ""
		}
	}
	runtime.fnos = client
	handler := HandlerWithRuntime("test", runtime)

	addGatewayHeaders := func(req *http.Request) {
		req.Header.Set("X-Trim-Userid", "1000")
		req.Header.Set("X-Trim-Isadmin", "true")
		req.Header.Set("X-Trim-Username", "admin")
	}

	// 1. Context resolves authorized paths and semantic path names.
	req := httptest.NewRequest(http.MethodGet, "/api/fs/context?target="+subVisible, nil)
	addGatewayHeaders(req)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("fs context: %d %s", resp.Code, resp.Body.String())
	}
	var ctxResp FSContextResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &ctxResp); err != nil {
		t.Fatal(err)
	}
	if !ctxResp.InFnos || !ctxResp.OpenAPIAvailable || !ctxResp.IsAdmin || ctxResp.UID != 1000 {
		t.Fatalf("unexpected context flags: %+v", ctxResp)
	}
	if len(ctxResp.AuthorizedPaths) != 1 || ctxResp.AuthorizedPaths[0].DisplayPath != "存储空间1/admin 的文件/照片" {
		t.Fatalf("unexpected authorized paths: %+v", ctxResp.AuthorizedPaths)
	}
	if ctxResp.Target == nil || ctxResp.Target.DisplayPath != "存储空间1/admin 的文件/照片/2026" || !ctxResp.Target.Writable || !ctxResp.Target.Authorized {
		t.Fatalf("unexpected target info: %+v", ctxResp.Target)
	}

	// 2. Listing authorized folder returns only readable subdirectories (filtering files and unreadable ACL dirs).
	req = httptest.NewRequest(http.MethodGet, "/api/fs/list?path="+sharedDir, nil)
	addGatewayHeaders(req)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("fs list: %d %s", resp.Code, resp.Body.String())
	}
	var listResp FSListResponse
	if err := json.Unmarshal(resp.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.DisplayPath != "存储空间1/admin 的文件/照片" || listResp.Parent != "" {
		t.Fatalf("unexpected list header: %+v", listResp)
	}
	if len(listResp.Entries) != 2 || listResp.Entries[0].Name != "2026" || !listResp.Entries[0].Writable || listResp.Entries[1].Name != "readonly" || listResp.Entries[1].Writable {
		t.Fatalf("unexpected entries: %+v", listResp.Entries)
	}

	// 3. Listing outside authorized root or with traversal is rejected.
	req = httptest.NewRequest(http.MethodGet, "/api/fs/list?path="+outsideDir, nil)
	addGatewayHeaders(req)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("expected 403 outside root, got %d %s", resp.Code, resp.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/api/fs/list?path="+sharedDir+"/../outside", nil)
	addGatewayHeaders(req)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on dotdot traversal, got %d", resp.Code)
	}

	// 4. Mkdir creates a folder inside writable authorized directory and rejects read-only parent.
	mkReq := httptest.NewRequest(http.MethodPost, "/api/fs/mkdir", bytes.NewBufferString(`{"parent":`+jsonQuote(subVisible)+`,"name":"LUMIX-S9"}`))
	mkReq.Header.Set("Content-Type", "application/json")
	mkReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	addGatewayHeaders(mkReq)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, mkReq)
	if resp.Code != http.StatusCreated {
		t.Fatalf("mkdir: %d %s", resp.Code, resp.Body.String())
	}
	var created FSPathInfo
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil || created.DisplayPath != "存储空间1/admin 的文件/照片/2026/LUMIX-S9" {
		t.Fatalf("unexpected created dir: %+v %v", created, err)
	}

	roMkReq := httptest.NewRequest(http.MethodPost, "/api/fs/mkdir", bytes.NewBufferString(`{"parent":`+jsonQuote(subReadOnly)+`,"name":"Denied"}`))
	roMkReq.Header.Set("Content-Type", "application/json")
	roMkReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	addGatewayHeaders(roMkReq)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, roMkReq)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on read-only mkdir, got %d %s", resp.Code, resp.Body.String())
	}

	// 5. PUT /api/config rejects read-only targetDirectory via ACL and accepts writable one.
	badCfg := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(`{"discoveryMethod":"manual","targetDirectory":`+jsonQuote(subReadOnly)+`,"syncType":"photos","concurrency":1}`))
	badCfg.Header.Set("Content-Type", "application/json")
	addGatewayHeaders(badCfg)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, badCfg)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for read-only targetDirectory, got %d %s", resp.Code, resp.Body.String())
	}

	goodCfg := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewBufferString(`{"discoveryMethod":"manual","targetDirectory":`+jsonQuote(created.Path)+`,"syncType":"photos","concurrency":1}`))
	goodCfg.Header.Set("Content-Type", "application/json")
	addGatewayHeaders(goodCfg)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, goodCfg)
	if resp.Code != http.StatusOK {
		t.Fatalf("expected 200 for writable targetDirectory, got %d %s", resp.Code, resp.Body.String())
	}
}

func TestAuthCallbackAndSDKAssets(t *testing.T) {
	handler := Handler("test-version")
	for _, tc := range []struct {
		path   string
		expect string
	}{
		{"/auth-callback", `from '/ui/trim-web-app.js'`},
		{"/app/lumixsync/auth-callback", `from '/app/lumixsync/ui/trim-web-app.js'`},
	} {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), tc.expect) {
			t.Fatalf("%s: %d %s", tc.path, resp.Code, resp.Body.String())
		}
	}
	for _, asset := range []string{"/ui/trim-web-app.js", "/ui/trim.js", "/ui/views/dirpicker.js"} {
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, asset, nil))
		if resp.Code != http.StatusOK || resp.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || resp.Body.Len() == 0 {
			t.Fatalf("%s: %d %q", asset, resp.Code, resp.Header().Get("Content-Type"))
		}
	}
}

func TestLocalDevFilesystemBrowseFallback(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "AlbumA")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	runtime, err := NewRuntime("dev", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	client := newFnosOpenAPI(filepath.Join(t.TempDir(), "missing.sock"))
	client.envLookup = func(string) string { return "" }
	runtime.fnos = client
	handler := HandlerWithRuntime("dev", runtime)

	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/fs/context", nil))
	var ctxResp FSContextResponse
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &ctxResp) != nil || ctxResp.InFnos || ctxResp.OpenAPIAvailable || len(ctxResp.AuthorizedPaths) == 0 {
		t.Fatalf("unexpected local fs context: %d %s", resp.Code, resp.Body.String())
	}

	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/fs/list?path="+dir, nil))
	var listResp FSListResponse
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &listResp) != nil || len(listResp.Entries) != 1 || listResp.Entries[0].Name != "AlbumA" {
		t.Fatalf("unexpected local fs list: %d %s", resp.Code, resp.Body.String())
	}
}

func TestPreSyncACLCheckAndFnosDiagnostics(t *testing.T) {
	rootDir := t.TempDir()
	roDir := filepath.Join(rootDir, "readonly")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath := startMockFnosOpenAPI(t, func(reqName string, data map[string]any) (int, string, any) {
		if reqName == "trim.file.checkUserACL" {
			return 0, "", []fnosFileACL{{Path: roDir, Readable: true, Writable: false}}
		}
		return 0, "", map[string]any{"paths": []string{rootDir}}
	})
	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	client := newFnosOpenAPI(sockPath)
	client.envLookup = func(key string) string {
		switch key {
		case "TRIM_API_TOKEN":
			return "test-token-123"
		case "TRIM_APPNAME":
			return "lumixsync"
		case "TRIM_SYS_VERSION":
			return "1.2.0401"
		case "TRIM_SYS_ARCH":
			return "x86"
		default:
			return ""
		}
	}
	runtime.fnos = client
	runtime.mu.Lock()
	runtime.config.TargetDirectory = roDir
	runtime.camera = &cameraSession{device: lumixsync.Device{UDN: "uuid:test"}, token: "tok"}
	runtime.mu.Unlock()

	handler := HandlerWithRuntime("test", runtime)
	req := httptest.NewRequest(http.MethodPost, "/api/task?action=start", nil)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("X-Trim-Userid", "1000")
	req.Header.Set("X-Trim-Isadmin", "true")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "没有写入权限") {
		t.Fatalf("expected pre-sync ACL rejection, got %d %s", resp.Code, resp.Body.String())
	}

	diagResp := httptest.NewRecorder()
	handler.ServeHTTP(diagResp, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	body := diagResp.Body.String()
	if diagResp.Code != http.StatusOK || !strings.Contains(body, `"openApiAvailable":true`) || !strings.Contains(body, `"sysVersion":"1.2.0401"`) || strings.Contains(body, "test-token-123") || strings.Contains(body, roDir) {
		t.Fatalf("unexpected diagnostics payload: %d %s", diagResp.Code, body)
	}

	if msg := friendlyTaskError(os.ErrPermission); !strings.Contains(msg, "无写入权限") {
		t.Fatalf("unexpected permission error message: %q", msg)
	}
	if msg := friendlyTaskError(errors.New("write /vol1/a.jpg: no space left on device")); !strings.Contains(msg, "存储空间不足") {
		t.Fatalf("unexpected space error message: %q", msg)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
