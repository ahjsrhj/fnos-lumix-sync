package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fnos-lumix-sync/internal/lumixsync"
)

func TestLogRoutes(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.logs.Clear()
	runtime.logs.Info("pairing", "启动配对流程", map[string]string{"mode": "manual"})
	runtime.logs.Error("discovery", "探测失败", map[string]string{"error": "timeout"})
	handler := HandlerWithRuntime("test", runtime)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/logs?limit=50", nil))
	var snapshot struct {
		Entries []lumixsync.LogEntry `json:"entries"`
		LastSeq uint64               `json:"lastSeq"`
		Count   int                  `json:"count"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &snapshot) != nil {
		t.Fatalf("snapshot failed: %d %s", response.Code, response.Body.String())
	}
	if snapshot.Count != 2 || len(snapshot.Entries) != 2 || snapshot.LastSeq == 0 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}

	// Level filtering keeps only errors.
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/logs?level=error", nil))
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || len(snapshot.Entries) != 1 || snapshot.Entries[0].Level != "error" {
		t.Fatalf("level filter failed: %s", response.Body.String())
	}

	// Scope filtering.
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/logs?scope=pairing", nil))
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || len(snapshot.Entries) != 1 || snapshot.Entries[0].Scope != "pairing" {
		t.Fatalf("scope filter failed: %s", response.Body.String())
	}

	// Clearing requires the AJAX header and empties the buffer.
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/api/logs", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("clear without header should be rejected: %d", response.Code)
	}
	clearRequest := httptest.NewRequest(http.MethodDelete, "/api/logs", nil)
	clearRequest.Header.Set("X-Requested-With", "XMLHttpRequest")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, clearRequest)
	if response.Code != http.StatusOK {
		t.Fatalf("clear failed: %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil || len(snapshot.Entries) != 1 || snapshot.Entries[0].Message != "日志已清空（由界面触发）" {
		t.Fatalf("buffer not cleared: %s", response.Body.String())
	}
}

func TestLogPagination(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.logs.Clear()
	for index := 1; index <= 5; index++ {
		runtime.logs.Info("test", fmt.Sprintf("entry-%d", index), nil)
	}
	handler := HandlerWithRuntime("test", runtime)

	var page struct {
		Entries []lumixsync.LogEntry `json:"entries"`
		HasMore bool                 `json:"hasMore"`
	}
	load := func(target string) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil {
			t.Fatalf("load %s failed: %d %s", target, response.Code, response.Body.String())
		}
	}

	load("/api/logs?limit=2")
	if len(page.Entries) != 2 || page.Entries[0].Message != "entry-4" || page.Entries[1].Message != "entry-5" || !page.HasMore {
		t.Fatalf("unexpected newest page: %+v", page)
	}
	load(fmt.Sprintf("/api/logs?before=%d&limit=2", page.Entries[0].Seq))
	if len(page.Entries) != 2 || page.Entries[0].Message != "entry-2" || page.Entries[1].Message != "entry-3" || !page.HasMore {
		t.Fatalf("unexpected older page: %+v", page)
	}
	load(fmt.Sprintf("/api/logs?before=%d&limit=2", page.Entries[0].Seq))
	if len(page.Entries) != 1 || page.Entries[0].Message != "entry-1" || page.HasMore {
		t.Fatalf("unexpected oldest page: %+v", page)
	}
}

func TestLogsNeverExposeSessionToken(t *testing.T) {
	runtime, _ := NewRuntime("test", "")
	defer runtime.Close()
	runtime.logs.Clear()
	const token = "super-secret-session-token"
	lumixsync.RegisterSecret(token)
	runtime.logs.Info("pairing", "相机已确认配对", map[string]string{"session": token})
	runtime.logs.Debug("cam.cgi", "相机响应内容", map[string]string{"body": lumixsync.SanitizeBody("ok,DC-S9,normal,0,"+token, 200)})

	handler := HandlerWithRuntime("test", runtime)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/logs", nil))
	if strings.Contains(response.Body.String(), token) {
		t.Fatalf("session token leaked into log API: %s", response.Body.String())
	}
}

func TestConnectionTestRouteRequiresPost(t *testing.T) {
	handler := Handler("test")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/connection-test", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", response.Code)
	}
}
