package lumixsync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExplicitEnterPlayback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("mode") != "camcmd" || request.URL.Query().Get("value") != "playmode" || request.Header.Get("X-SESSION_ID") != "session" {
			t.Error("unexpected playback request")
		}
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer server.Close()
	client, _ := NewClient(server.URL, server.Client())
	if err := client.EnterPlayback(context.Background(), "session"); err != nil {
		t.Fatal(err)
	}
	if err := client.EnterPlayback(context.Background(), ""); err == nil {
		t.Fatal("accepted missing session")
	}
}

func TestEnsurePlaybackReadyPollsBusyAndContentInfo(t *testing.T) {
	playCalls := 0
	infoCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		q := request.URL.Query()
		switch q.Get("mode") {
		case "camcmd":
			if q.Get("value") != "playmode" {
				t.Errorf("unexpected camcmd: %s", q.Get("value"))
			}
			playCalls++
			if playCalls == 1 {
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "get_content_info":
			infoCalls++
			if infoCalls == 1 {
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>4294967295</total_content_number></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>12</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected mode: %s", q.Get("mode"))
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 1
	if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
		t.Fatalf("EnsurePlaybackReady failed: %v", err)
	}
	if playCalls != 2 || infoCalls != 2 {
		t.Fatalf("expected 2 playmode and 2 get_content_info calls, got %d and %d", playCalls, infoCalls)
	}
}
