package lumixsync

import (
	"strings"
	"testing"
)

func TestMaskCameraReply(t *testing.T) {
	cases := map[string]string{
		"ok,12345678":                            "ok,[redacted]",
		"ok,DC-S9,normal,0,super-secret-token":   "ok,DC-S9,normal,0,[redacted]",
		"ok,onlysession":                         "ok,[redacted]",
		"ok_under_research,Confirm":              "ok_under_research,Confirm",
		"<camrply><result>ok</result></camrply>": "<camrply><result>ok</result></camrply>",
	}
	for input, want := range cases {
		if got := maskCameraReply(input); got != want {
			t.Errorf("maskCameraReply(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRegisteredSecretMasked(t *testing.T) {
	RegisterSecret("session-token-abc123")
	if got := SanitizeLogValue("body=ok,x,session-token-abc123"); got != "body=ok,x,[redacted]" {
		t.Fatalf("registered secret leaked: %q", got)
	}
	if got := SanitizeBody("ok,DC-S9,normal,0,session-token-abc123", 200); got != "ok,DC-S9,normal,0,[redacted]" {
		t.Fatalf("body secret leaked: %q", got)
	}
}

func TestSanitizeRemovesCredentials(t *testing.T) {
	if got := SanitizeLogValue("value2=0b395a74162f473f87a9cb71"); got != "value2=[redacted]" {
		t.Fatalf("pairing payload leaked: %q", got)
	}
	if got := SanitizeLogValue("X-SESSION_ID=abc123"); got != "X-SESSION_ID=[redacted]" {
		t.Fatalf("session header leaked: %q", got)
	}
	if got := redactURL("http://192.168.1.5:60606/Lumix/Server0/ddd?mode=getstate"); got != "http://192.168.1.5:60606/Lumix/Server0/ddd?[redacted]" {
		t.Fatalf("url query leaked: %q", got)
	}
	if got := SanitizeLogValue("dial tcp 10.0.0.2:60606: connect: connection refused"); !strings.Contains(got, "connection refused") {
		t.Fatalf("diagnostic detail was lost: %q", got)
	}
}

func TestHubSnapshotAndSubscribe(t *testing.T) {
	hub := NewLogHub(8)
	hub.Info("test", "first", map[string]string{"a": "1"})
	hub.Error("test", "second", nil)
	entries := hub.Snapshot(0, 10)
	if len(entries) != 2 || entries[0].Message != "first" || entries[1].Level != "error" {
		t.Fatalf("unexpected snapshot: %+v", entries)
	}
	if got := hub.Snapshot(entries[0].Seq, 10); len(got) != 1 || got[0].Message != "second" {
		t.Fatalf("after filter failed: %+v", got)
	}
	channel, unsubscribe := hub.Subscribe()
	hub.Warn("test", "third", nil)
	select {
	case entry := <-channel:
		if entry.Message != "third" || entry.Level != "warn" {
			t.Fatalf("unexpected live entry: %+v", entry)
		}
	default:
		t.Fatal("subscriber did not receive entry")
	}
	unsubscribe()
	if hub.LastSeq() != 3 {
		t.Fatalf("unexpected last seq: %d", hub.LastSeq())
	}
}

func TestHubSnapshotBefore(t *testing.T) {
	hub := NewLogHub(8)
	for _, message := range []string{"one", "two", "three", "four", "five"} {
		hub.Info("test", message, nil)
	}

	latest, hasMore := hub.SnapshotBefore(0, 2)
	if len(latest) != 2 || latest[0].Message != "four" || latest[1].Message != "five" || !hasMore {
		t.Fatalf("unexpected latest page: %+v hasMore=%t", latest, hasMore)
	}
	older, hasMore := hub.SnapshotBefore(latest[0].Seq, 2)
	if len(older) != 2 || older[0].Message != "two" || older[1].Message != "three" || !hasMore {
		t.Fatalf("unexpected older page: %+v hasMore=%t", older, hasMore)
	}
	oldest, hasMore := hub.SnapshotBefore(older[0].Seq, 2)
	if len(oldest) != 1 || oldest[0].Message != "one" || hasMore {
		t.Fatalf("unexpected oldest page: %+v hasMore=%t", oldest, hasMore)
	}
	empty, hasMore := hub.SnapshotBefore(oldest[0].Seq, 2)
	if len(empty) != 0 || hasMore {
		t.Fatalf("expected empty page, got %+v hasMore=%t", empty, hasMore)
	}
}
