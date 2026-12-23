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
	"time"
)

func TestEncodeReferenceVectors(t *testing.T) {
	for _, test := range []struct{ value, expected string }{
		{"lumix-autosave", "113b417e0d37196a19255b6687a95164"},
		{DefaultClientName, "0b395a74162f473f87a9cb71"},
		{"4D454930-0100-1000-8001-ABCDEF012345", "4d62702648650d264867043f48671922407b0422556704223c157653496672574d620720"},
	} {
		if actual := encodeValue(test.value, 0x12345678); actual != test.expected {
			t.Fatalf("encoding mismatch: %s", actual)
		}
	}
	// Key == 0 must substitute defaultPairingKey (0x9032782C, -1875740628 in LUMIX Sync N5/o.b).
	if encodeValue(DefaultClientName, 0) != encodeValue(DefaultClientName, defaultPairingKey) {
		t.Fatal("key 0 did not use defaultPairingKey")
	}
	const id = "4D454930-0100-1000-8001-ABCDEF012345"
	if err := validateIdentity(id, DefaultClientName); err != nil {
		t.Fatalf("default client name should be valid: %v", err)
	}
	if err := validateIdentity(id, "飞牛同步"); err == nil {
		t.Fatal("expected non-ASCII client name to be rejected")
	}
}

func TestPairingAndSession(t *testing.T) {
	const id = "4D454930-0100-1000-8001-ABCDEF012345"
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/cam.cgi" || request.Header.Get("User-Agent") != "LUMIX Sync" {
			t.Errorf("unexpected request")
		}
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			fmt.Fprint(response, "ok,12345678")
		case "req_acc_e":
			if request.URL.Query().Get("value") != encodeValue(id, 0x12345678) || request.URL.Query().Get("value2") != encodeValue(DefaultClientName, 0x12345678) {
				t.Error("unexpected pairing parameters")
			}
			count++
			switch count {
			case 1:
				fmt.Fprint(response, "ok_under_research_no_msg,")
			case 2:
				fmt.Fprint(response, "ok_under_research,Confirm,")
			default:
				fmt.Fprint(response, "ok,Camera,normal,0,session-token")
			}
		default:
			if request.URL.Query().Get("mode") != "getstate" || request.Header.Get("X-SESSION_ID") != "session-token" {
				t.Error("missing session")
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.Begin(context.Background(), id, DefaultClientName, "Camera")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"pending", "awaiting_confirmation", "connected"} {
		result, err := pairing.Poll(context.Background())
		if err != nil || result.State != expected {
			t.Fatalf("state %q: %v", result.State, err)
		}
		if expected == "connected" {
			if result.Mode != "normal" || result.CameraName != "Camera" {
				t.Fatalf("unexpected result metadata: %+v", result)
			}
			state, err := client.GetState(context.Background(), result.Session)
			if err != nil || !strings.Contains(state, "<result>ok</result>") {
				t.Fatalf("state %q: %v", state, err)
			}
		}
	}
}

func TestLegacyPairingAndFourFieldResponse(t *testing.T) {
	const id = "4D454930-0100-1000-8001-ABCDEF012345"
	var sawLegacyQuery string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			t.Error("legacy device should not call req_acc_g")
		case "req_acc":
			sawLegacyQuery = request.URL.RawQuery
			fmt.Fprint(response, "ok,DMC-GH4,normal,0")
		default:
			if request.Header.Get("X-SESSION_ID") != "" {
				t.Errorf("unexpected session header for legacy camera: %q", request.Header.Get("X-SESSION_ID"))
			}
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.BeginForDevice(context.Background(), id, "My NAS", Device{Name: "DMC-GH4", Capability: "0"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := pairing.Poll(context.Background())
	if err != nil || result.State != "connected" || result.Session != "" || result.Mode != "normal" {
		t.Fatalf("unexpected legacy pairing result: %+v %v", result, err)
	}
	if !strings.Contains(sawLegacyQuery, "value2=My%20NAS") {
		t.Fatalf("expected RFC 3986 %%20 encoding in legacy req_acc query: %q", sawLegacyQuery)
	}
	if _, err := client.GetState(context.Background(), result.Session); err != nil {
		t.Fatalf("sessionless GetState failed: %v", err)
	}
}

func TestGetStateDistinguishesCameraBusy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetState(context.Background(), "session"); !errors.Is(err, ErrCameraBusy) {
		t.Fatalf("expected ErrCameraBusy, got %v", err)
	}
}

func TestGetStatePreservesCameraResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.GetState(context.Background(), "session")
	if err == nil || !strings.Contains(err.Error(), "camera rejected state request: err_critical") {
		t.Fatalf("camera result was lost: %v", err)
	}
	if got := CameraResult(err); got != "err_critical" {
		t.Fatalf("unexpected camera result: %q", got)
	}
}

func TestWaitForStateRetriesBusy(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		calls++
		if calls == 1 {
			fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
			return
		}
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = 1
	if err := client.WaitForState(context.Background(), "session"); err != nil {
		t.Fatalf("WaitForState failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected busy state to be retried once, got %d calls", calls)
	}
}

func TestGetStateQuietSuppressesRequestLogs(t *testing.T) {
	var critical int32
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if atomic.LoadInt32(&critical) != 0 {
			fmt.Fprint(response, "<camrply><result>err_critical</result></camrply>")
			return
		}
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}

	before := DefaultLogHub().LastSeq()
	if _, err := client.GetStateQuiet(context.Background(), "session"); err != nil {
		t.Fatalf("quiet state request failed: %v", err)
	}
	atomic.StoreInt32(&critical, 1)
	if _, err := client.GetStateQuiet(context.Background(), "session"); err == nil {
		t.Fatal("expected err_critical")
	}
	if entries := DefaultLogHub().Snapshot(before, 100); len(entries) != 0 {
		t.Fatalf("quiet keepalive emitted %d log entries: %+v", len(entries), entries)
	}
}

func TestPairingBusyRetryErrorsAndCancel(t *testing.T) {
	const id = "4D454930-0100-1000-8001-ABCDEF012345"
	keyAttempts := 0
	pollAttempts := 0
	cancelledValue := ""
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Query().Get("type") {
		case "req_acc_g":
			keyAttempts++
			if keyAttempts == 1 {
				response.Header().Set("Content-Type", "text/xml")
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
				return
			}
			fmt.Fprint(response, "ok,00000000")
		case "req_acc_e":
			pollAttempts++
			switch pollAttempts {
			case 1:
				response.Header().Set("Content-Type", "text/xml")
				fmt.Fprint(response, "<camrply><result>err_busy</result></camrply>")
			case 2:
				fmt.Fprint(response, "err_others_requesting,Camera,normal,0")
			default:
				fmt.Fprint(response, "err_user_refused,Camera,normal,0")
			}
		case "req_acc_can":
			cancelledValue = request.URL.Query().Get("value")
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.retryDelay = time.Millisecond

	pairing, err := client.Begin(context.Background(), id, DefaultClientName, "Camera")
	if err != nil || keyAttempts != 2 {
		t.Fatalf("expected err_busy retry on req_acc_g: attempts=%d err=%v", keyAttempts, err)
	}
	if res, err := pairing.Poll(context.Background()); err != nil || res.State != "pending" {
		t.Fatalf("expected pending on XML err_busy: %+v %v", res, err)
	}
	if _, err := pairing.Poll(context.Background()); !errors.Is(err, ErrOthersRequesting) {
		t.Fatalf("expected ErrOthersRequesting, got %v", err)
	}
	if _, err := pairing.Poll(context.Background()); !errors.Is(err, ErrUserRefused) {
		t.Fatalf("expected ErrUserRefused, got %v", err)
	}
	if err := pairing.Cancel(context.Background()); err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
	if cancelledValue != encodeValue(id, defaultPairingKey) {
		t.Fatalf("req_acc_can sent wrong value: %q", cancelledValue)
	}
}

func TestInvalidResponsesAndRedaction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, "invalid,secret-value")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	id, err := NewClientID()
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Begin(context.Background(), id, "test", "Camera")
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := NewClient("http://user:password@example.com", nil); err == nil {
		t.Fatal("accepted credentials in origin")
	}
}

func TestNormalizePairingFields(t *testing.T) {
	tests := []struct{ response, camera, session string }{
		{"ok,Camera,normal,mode,session,extra", "Camera", "session"},
		{"ok,My,Camera,normal,mode,session,extra", "My,Camera", "session"},
		{"ok,my,camera,normal,mode,session", "My,Camera", "session"},
	}
	for _, test := range tests {
		fields := normalizePairingFields(test.response, test.camera)
		if len(fields) < 5 || fields[4] != test.session {
			t.Fatalf("incorrect session field: %#v", fields)
		}
	}
}
