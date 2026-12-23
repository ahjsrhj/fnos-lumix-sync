package lumixsync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

func TestWaitForStateAllowsRecModeDuringPairing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("mode") != "getstate" {
			t.Errorf("unexpected request: %s", request.URL.RawQuery)
		}
		fmt.Fprint(response, "<camrply><result>ok</result><cammode>rec</cammode></camrply>")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.WaitForState(context.Background(), "session"); err != nil {
		t.Fatalf("pairing state handshake must not require playback mode: %v", err)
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

func TestEnsurePlaybackReadyReassertsPlayModeAndWaitsThroughLongBusy(t *testing.T) {
	var mu sync.Mutex
	playCalls := 0
	stateCalls := 0
	infoCalls := 0
	cameraMode := "rec"
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			playCalls++
			if playCalls >= 2 {
				cameraMode = "play"
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			stateCalls++
			fmt.Fprintf(response, "<camrply><result>ok</result><state><cammode>%s</cammode></state></camrply>", cameraMode)
		case "get_content_info":
			infoCalls++
			if infoCalls <= 30 {
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>42</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = time.Millisecond
	if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
		t.Fatalf("EnsurePlaybackReady failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if playCalls != 2 {
		t.Fatalf("expected playmode to be reissued while cammode=rec, got %d calls", playCalls)
	}
	if stateCalls < 6 {
		t.Fatalf("expected rec checks followed by play confirmation, got %d getstate calls", stateCalls)
	}
	if infoCalls != 31 {
		t.Fatalf("expected 30 busy polls plus one ready reply, got %d get_content_info calls", infoCalls)
	}
}

func TestEnsurePlaybackReadyWaitsPastPreviousFifteenAttemptLimit(t *testing.T) {
	var infoCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			fmt.Fprint(response, "<camrply><result>ok</result><cammode>play</cammode></camrply>")
		case "get_content_info":
			if atomic.AddInt32(&infoCalls, 1) <= 40 {
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>0</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = time.Millisecond
	if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
		t.Fatalf("EnsurePlaybackReady failed after long media DB wait: %v", err)
	}
	if got := atomic.LoadInt32(&infoCalls); got != 41 {
		t.Fatalf("expected 40 busy polls plus one ready reply, got %d", got)
	}
}

func TestEnsurePlaybackReadyStopsPromptlyWhenContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var infoCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			fmt.Fprint(response, "<camrply><result>ok</result><cammode>play</cammode></camrply>")
		case "get_content_info":
			call := atomic.AddInt32(&infoCalls, 1)
			if call == 4 {
				cancel()
			}
			fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 20 * time.Millisecond
	started := time.Now()
	err = client.EnsurePlaybackReady(ctx, "session")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("cancellation took too long: %s", elapsed)
	}
	stoppedAt := atomic.LoadInt32(&infoCalls)
	if stoppedAt > 5 {
		t.Fatalf("kept polling after cancellation: %d calls", stoppedAt)
	}
	time.Sleep(60 * time.Millisecond)
	if got := atomic.LoadInt32(&infoCalls); got != stoppedAt {
		t.Fatalf("polling continued after return: before=%d after=%d", stoppedAt, got)
	}
}

func TestEnsurePlaybackReadyHonorsCallerDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			fmt.Fprint(response, "<camrply><result>ok</result><cammode>play</cammode></camrply>")
		case "get_content_info":
			fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 5 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel()
	err = client.EnsurePlaybackReady(ctx, "session")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected caller deadline, got %v", err)
	}
}

type quietRecorderTransport struct {
	base  http.RoundTripper
	mu    sync.Mutex
	quiet []bool
}

func (transport *quietRecorderTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Query().Get("mode") == "get_content_info" {
		transport.mu.Lock()
		transport.quiet = append(transport.quiet, isQuietCameraRequest(request.Context()))
		transport.mu.Unlock()
	}
	return transport.base.RoundTrip(request)
}

func TestEnsurePlaybackReadyQuietsRepeatedBusyContentInfoPolls(t *testing.T) {
	var infoCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("mode") {
		case "camcmd":
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		case "getstate":
			fmt.Fprint(response, "<camrply><result>ok</result><cammode>play</cammode></camrply>")
		case "get_content_info":
			if atomic.AddInt32(&infoCalls, 1) <= 3 {
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>0</total_content_number><current_position>0</current_position></camrply>")
		default:
			t.Errorf("unexpected mode: %s", request.URL.RawQuery)
		}
	}))
	defer server.Close()

	base := server.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport := &quietRecorderTransport{base: base}
	client, err := NewClient(server.URL, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = time.Millisecond
	if err := client.EnsurePlaybackReady(context.Background(), "session"); err != nil {
		t.Fatalf("EnsurePlaybackReady failed: %v", err)
	}

	transport.mu.Lock()
	defer transport.mu.Unlock()
	want := []bool{false, true, true, true}
	if fmt.Sprint(transport.quiet) != fmt.Sprint(want) {
		t.Fatalf("unexpected quiet flags for content info polls: got %v, want %v", transport.quiet, want)
	}
}
