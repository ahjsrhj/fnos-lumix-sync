package lumixsync

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

// TestMediaSendsExactSessionHeaderOnTheWire asserts the bytes on the socket, not
// the map seen by a RoundTripper: Header.Set would canonicalize X-SESSION_ID to
// X-Session_id, and LUMIX Sync sends the upper-case spelling verbatim.
func TestMediaSendsExactSessionHeaderOnTheWire(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	raw := make(chan string, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		var request strings.Builder
		for {
			line, readErr := reader.ReadString('\n')
			request.WriteString(line)
			if readErr != nil || line == "\r\n" {
				break
			}
		}
		raw <- request.String()
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nimage"))
	}()
	client, err := NewMediaClient("127.0.0.1", "session", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Open(context.Background(), "http://"+listener.Addr().String()+"/photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	select {
	case wire := <-raw:
		if !strings.Contains(wire, "X-SESSION_ID: session\r\n") {
			t.Fatalf("session header was not sent verbatim:\n%s", wire)
		}
		if strings.Contains(wire, "X-Session_id") {
			t.Fatalf("session header was canonicalized:\n%s", wire)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("camera request never arrived")
	}
}

func TestIdleTimeoutBodyNormalEOFCancelsRequest(t *testing.T) {
	cancelled := false
	body := &idleTimeoutBody{
		body:    io.NopCloser(strings.NewReader("image")),
		cancel:  func() { cancelled = true },
		timeout: time.Second,
	}
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if !cancelled {
		t.Fatal("normal response completion leaked the request context")
	}
}

func TestMediaKeepaliveFiresOncePerSecondAndNotOnFailure(t *testing.T) {
	var calls int32
	body := &idleTimeoutBody{
		body:    io.NopCloser(strings.NewReader("image")),
		cancel:  func() {},
		timeout: time.Second,
		ctx:     context.Background(),
		keepalive: func(context.Context) {
			atomic.AddInt32(&calls, 1)
		},
		lastTick: time.Now().Unix(),
	}
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("keepalive fired %d times within the same wall-clock second", got)
	}

	stale := &idleTimeoutBody{
		body:    io.NopCloser(strings.NewReader("image")),
		cancel:  func() {},
		timeout: time.Second,
		ctx:     context.Background(),
		keepalive: func(context.Context) {
			atomic.AddInt32(&calls, 1)
		},
		lastTick: time.Now().Unix() - 1,
	}
	if _, err := io.ReadAll(stale); err != nil {
		t.Fatal(err)
	}
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected exactly one keepalive after the second changed, got %d", got)
	}
}

func TestMediaKeepaliveFailureDoesNotAbortTransfer(t *testing.T) {
	body := &idleTimeoutBody{
		body:    io.NopCloser(strings.NewReader("image")),
		cancel:  func() {},
		timeout: time.Second,
		ctx:     context.Background(),
		keepalive: func(context.Context) {
			// A busy camera must not surface as a read error; LUMIX Sync's
			// callback just returns and retries on the next second.
		},
		lastTick: time.Now().Unix() - 1,
	}
	data, err := io.ReadAll(body)
	if err != nil || string(data) != "image" {
		t.Fatalf("keepalive disrupted the transfer: %q %v", data, err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCameraIOLeaseAllowsReentrantQuietState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
	}))
	defer server.Close()
	io := NewCameraIO()
	client, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.SetCameraIO(io)
	heldCtx, release, err := io.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := client.TryGetStateQuiet(context.Background(), "session"); !errors.Is(err, ErrCameraIOBusy) {
		t.Fatalf("expected busy camera I/O lease, got %v", err)
	}
	if _, err := client.GetStateQuiet(heldCtx, "session"); err != nil {
		t.Fatalf("reentrant synchronous keepalive failed: %v", err)
	}
}

func TestMediaOpenHoldsCameraIOLeaseUntilClose(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/cam.cgi" {
			fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			return
		}
		fmt.Fprint(response, "image")
	}))
	defer server.Close()
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	io := NewCameraIO()
	media, err := NewMediaClient(ip, "session", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	media.SetCameraIO(io)
	cameraClient, err := NewClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	cameraClient.SetCameraIO(io)

	response, err := media.Open(context.Background(), server.URL+"/image.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cameraClient.TryGetStateQuiet(context.Background(), "session"); !errors.Is(err, ErrCameraIOBusy) {
		response.Body.Close()
		t.Fatalf("media stream did not hold the camera I/O lease: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cameraClient.TryGetStateQuiet(context.Background(), "session"); err != nil {
		t.Fatalf("camera I/O lease was not released on body close: %v", err)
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
