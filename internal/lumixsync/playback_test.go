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
