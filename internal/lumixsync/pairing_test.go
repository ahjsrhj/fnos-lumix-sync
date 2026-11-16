package lumixsync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEncodeReferenceVectors(t *testing.T) {
	for _, test := range []struct{ value, expected string }{
		{"lumix-autosave", "113b417e0d37196a19255b6687a95164"},
		{"4D454930-0100-1000-8001-ABCDEF012345", "4d62702648650d264867043f48671922407b0422556704223c157653496672574d620720"},
	} {
		if actual := encodeValue(test.value, 0x12345678); actual != test.expected {
			t.Fatalf("encoding mismatch: %s", actual)
		}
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
			if request.URL.Query().Get("value") != encodeValue(id, 0x12345678) || request.URL.Query().Get("value2") != encodeValue("lumix-autosave", 0x12345678) {
				t.Error("unexpected pairing parameters")
			}
			count++
			switch count {
			case 1:
				fmt.Fprint(response, "ok_under_research_no_msg,")
			case 2:
				fmt.Fprint(response, "ok_under_research,Confirm,")
			default:
				fmt.Fprint(response, "ok,session-token")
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
	pairing, err := client.Begin(context.Background(), id, "lumix-autosave", "Camera")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"pending", "awaiting_confirmation", "connected"} {
		result, err := pairing.Poll(context.Background())
		if err != nil || result.State != expected {
			t.Fatalf("state %q: %v", result.State, err)
		}
		if expected == "connected" {
			state, err := client.GetState(context.Background(), result.Session)
			if err != nil || !strings.Contains(state, "<result>ok</result>") {
				t.Fatalf("state %q: %v", state, err)
			}
		}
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
