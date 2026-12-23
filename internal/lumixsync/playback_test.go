package lumixsync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	stateCalls := 0
	infoCalls := 0
	var sequence []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		q := request.URL.Query()
		switch q.Get("mode") {
		case "camcmd":
			if q.Get("value") != "playmode" {
				t.Errorf("unexpected camcmd: %s", q.Get("value"))
			}
			sequence = append(sequence, "playmode")
			playCalls++
			if playCalls == 1 {
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			sequence = append(sequence, "getstate")
			stateCalls++
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "get_content_info":
			sequence = append(sequence, "get_content_info")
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
	if playCalls != 2 || stateCalls != 1 || infoCalls != 2 {
		t.Fatalf("expected 2 playmode, 1 getstate, and 2 get_content_info calls, got %d, %d, and %d", playCalls, stateCalls, infoCalls)
	}
	want := []string{"playmode", "playmode", "getstate", "get_content_info", "get_content_info"}
	if fmt.Sprint(sequence) != fmt.Sprint(want) {
		t.Fatalf("unexpected playback sequence: got %v, want %v", sequence, want)
	}
}

func TestEnsurePlaybackReadyRetriesTransientTransitionResults(t *testing.T) {
	playCalls := 0
	stateCalls := 0
	infoCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			playCalls++
			if playCalls == 1 {
				fmt.Fprint(response, "<camrply><result>err_reject</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			stateCalls++
			switch stateCalls {
			case 1:
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
			case 2:
				fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
			default:
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			}
		case "get_content_info":
			infoCalls++
			switch infoCalls {
			case 1:
				fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
			case 2:
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>4294967295</total_content_number></camrply>")
			default:
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>7</total_content_number><current_position>0</current_position></camrply>")
			}
		default:
			t.Errorf("unexpected mode: %s", request.URL.Query().Get("mode"))
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 1
	if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
		t.Fatalf("EnsurePlaybackReady failed during transient transition: %v", err)
	}
	if playCalls != 2 || stateCalls != 3 || infoCalls != 3 {
		t.Fatalf("unexpected retry counts: play=%d state=%d info=%d", playCalls, stateCalls, infoCalls)
	}
}

func TestEnsurePlaybackReadyPreservesCriticalResult(t *testing.T) {
	stateCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			stateCalls++
			fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
		default:
			t.Errorf("content info should not run after repeated critical state: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 1
	err = client.EnsurePlaybackReady(context.Background(), "session")
	if err == nil || !strings.Contains(err.Error(), "err_critical") {
		t.Fatalf("expected err_critical, got %v", err)
	}
	if CameraResult(err) != "err_critical" || stateCalls != 3 {
		t.Fatalf("critical result or retry count lost: result=%q calls=%d err=%v", CameraResult(err), stateCalls, err)
	}
}

func TestEnsurePlaybackReadyReportsMediaDatabaseUnavailable(t *testing.T) {
	infoCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd", "getstate":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "get_content_info":
			infoCalls++
			fmt.Fprint(response, "<camrply><result>err_db</result></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 1
	err = client.EnsurePlaybackReady(context.Background(), "session")
	if err == nil || !strings.Contains(err.Error(), "media database") || !strings.Contains(err.Error(), "err_db") {
		t.Fatalf("unexpected err_db error: %v", err)
	}
	if CameraResult(err) != "err_db" || infoCalls != 1 {
		t.Fatalf("err_db should be returned without retrying: result=%q calls=%d", CameraResult(err), infoCalls)
	}
}

type failOnceForModeTransport struct {
	base   http.RoundTripper
	mode   string
	failed int32
}

func (transport *failOnceForModeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Query().Get("mode") == transport.mode && atomic.CompareAndSwapInt32(&transport.failed, 0, 1) {
		return nil, errors.New("connection reset by peer")
	}
	return transport.base.RoundTrip(request)
}

func TestEnsurePlaybackReadyRetriesTransientTransportErrors(t *testing.T) {
	for _, mode := range []string{"camcmd", "getstate", "get_content_info"} {
		t.Run(mode, func(t *testing.T) {
			var serverCalls int32
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				atomic.AddInt32(&serverCalls, 1)
				switch request.URL.Query().Get("mode") {
				case "camcmd":
					fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
				case "getstate":
					fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
				case "get_content_info":
					fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>1</total_content_number><current_position>0</current_position></camrply>")
				default:
					t.Errorf("unexpected mode: %s", request.URL.RawQuery)
				}
			}))
			defer server.Close()
			base := server.Client().Transport
			if base == nil {
				base = http.DefaultTransport
			}
			transport := &failOnceForModeTransport{
				base: base,
				mode: mode,
			}
			client, err := NewClient(server.URL, &http.Client{Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			client.retryDelay = 1
			if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
				t.Fatalf("transient %s transport error was not retried: %v", mode, err)
			}
			if atomic.LoadInt32(&transport.failed) != 1 || atomic.LoadInt32(&serverCalls) == 0 {
				t.Fatalf("expected one injected failure and a retry: failed=%d serverCalls=%d",
					atomic.LoadInt32(&transport.failed), atomic.LoadInt32(&serverCalls))
			}
		})
	}
}
