package lumixsync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMediaStreamAndHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("User-Agent") != "LUMIX Sync" || request.Header.Get("X-SESSION_ID") != "session" {
			t.Error("missing media headers")
		}
		fmt.Fprint(response, "image")
	}))
	defer server.Close()
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	client, err := NewMediaClient(ip, "session", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Open(context.Background(), server.URL+"/image.jpg?token=private")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "image" {
		t.Fatalf("invalid stream %q: %v", body, err)
	}
}

func TestMediaRejectsForeignTargetsAndRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		http.Redirect(response, request, "http://example.com/private", http.StatusFound)
	}))
	defer server.Close()
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	client, err := NewMediaClient(ip, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"http://example.com/photo", "http://127.0.0.2/photo", "http://user:password@" + ip + "/photo", "file:///etc/passwd", "http://" + ip + "/photo#fragment"} {
		if _, err := client.Open(context.Background(), value); err == nil {
			t.Errorf("accepted unsafe URL %q", value)
		}
	}
	if _, err := client.Open(context.Background(), server.URL+"/private?secret=token"); err == nil || strings.Contains(err.Error(), "token") || strings.Contains(err.Error(), "example.com") {
		t.Fatalf("redirect or secret leak: %v", err)
	}
}

func TestMediaTruncatedResponseIsObservable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Length", "10")
		fmt.Fprint(response, "short")
	}))
	defer server.Close()
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	client, _ := NewMediaClient(ip, "", server.Client())
	response, err := client.Open(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err != io.ErrUnexpectedEOF {
		t.Fatalf("expected truncated response, got %v", err)
	}
}

func TestMediaStalledBodyIsCancelled(t *testing.T) {
	stalled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Length", "10")
		response.WriteHeader(http.StatusOK)
		_, _ = response.Write([]byte("a"))
		if flusher, ok := response.(http.Flusher); ok {
			flusher.Flush()
		}
		<-request.Context().Done()
		close(stalled)
	}))
	defer server.Close()
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	client, err := NewMediaClient(ip, "", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.idleTimeout = 40 * time.Millisecond
	response, err := client.Open(context.Background(), server.URL+"/image.jpg")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	buffer := make([]byte, 8)
	if _, err := io.ReadFull(response.Body, buffer); err == nil || !errors.Is(err, ErrMediaStalled) || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("expected stalled transfer error, got %v", err)
	}
	select {
	case <-stalled:
	case <-time.After(time.Second):
		t.Fatal("camera request was not cancelled after transfer stalled")
	}
}
