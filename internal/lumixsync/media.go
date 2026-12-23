package lumixsync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrMediaStalled indicates the camera stopped sending media bytes for longer
// than the configured idle timeout.
var ErrMediaStalled = errors.New("camera media transfer stalled")

type MediaClient struct {
	address     net.IP
	client      *http.Client
	session     string
	idleTimeout time.Duration
	keepalive   func(context.Context)
	io          *CameraIO
}

func NewMediaClient(cameraIP, session string, client *http.Client) (*MediaClient, error) {
	address := net.ParseIP(cameraIP)
	if address == nil || strings.ContainsAny(session, "\r\n") {
		return nil, errors.New("invalid camera address or session")
	}
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DisableKeepAlives = true
		transport.ResponseHeaderTimeout = 15 * time.Second
		client = &http.Client{Transport: transport}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	copyClient = *WithTracing(&copyClient, "media")
	return &MediaClient{address: address, client: &copyClient, session: session, idleTimeout: 30 * time.Second}, nil
}

// SetKeepalive installs a callback that runs from inside the media read loop at
// most once per wall-clock second, after a successful read. LUMIX Sync keeps the
// camera session alive this way during a transfer: C5/a's progress callback
// compares System.currentTimeMillis()/1000 and synchronously issues getstate when
// the second changes, so media reads pause while the command is in flight and the
// camera never sees two concurrent request streams.
func (client *MediaClient) SetKeepalive(keepalive func(context.Context)) {
	client.keepalive = keepalive
}

// SetCameraIO installs the per-camera request coordinator. The media response
// body holds the lease until EOF/Close so no other camera request can overlap
// the stream; the keepalive callback runs synchronously from Read with a
// context marked as already owning that lease.
func (client *MediaClient) SetCameraIO(io *CameraIO) {
	client.io = io
}

func (client *MediaClient) Open(ctx context.Context, rawURL string) (*http.Response, error) {
	endpoint, err := client.parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	lockedCtx, release, err := client.io.Begin(ctx)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithCancel(lockedCtx)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		cancel()
		release()
		return nil, errors.New("invalid media request")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	setCameraSessionHeader(request, client.session)
	response, err := client.client.Do(request)
	if err != nil {
		cancel()
		release()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		DefaultLogHub().Error("media", "媒体下载请求失败", map[string]string{
			"url":   redactURL(endpoint.String()),
			"error": DescribeNetError(err),
		})
		return nil, fmt.Errorf("media request failed: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		cancel()
		release()
		DefaultLogHub().Warn("media", "媒体下载返回非 200", map[string]string{
			"url":    redactURL(endpoint.String()),
			"status": response.Status,
		})
		return nil, fmt.Errorf("camera media returned HTTP %d", response.StatusCode)
	}
	response.Body = &idleTimeoutBody{
		body:      response.Body,
		cancel:    cancel,
		timeout:   client.idleTimeout,
		url:       redactURL(endpoint.String()),
		ctx:       lockedCtx,
		keepalive: client.keepalive,
		release:   release,
		// Seed the second tracker so the first read does not immediately spend
		// a keepalive; C5/a's callback only fires once the wall-clock second
		// actually changes.
		lastTick: time.Now().Unix(),
	}
	DefaultLogHub().Debug("media", "媒体下载开始", map[string]string{
		"url":           redactURL(endpoint.String()),
		"contentType":   response.Header.Get("Content-Type"),
		"contentLength": lengthText(response.ContentLength),
	})
	return response, nil
}

func (client *MediaClient) ValidateURL(rawURL string) error {
	_, err := client.parseURL(rawURL)
	return err
}

func (client *MediaClient) parseURL(rawURL string) (*url.URL, error) {
	endpoint, err := url.Parse(rawURL)
	if err != nil || endpoint.Scheme != "http" || endpoint.Host == "" || endpoint.User != nil || endpoint.Fragment != "" || !client.address.Equal(net.ParseIP(endpoint.Hostname())) {
		return nil, errors.New("media URL does not belong to the camera")
	}
	return endpoint, nil
}

// idleTimeoutBody cancels a stalled media request when the camera stops sending
// bytes for longer than the configured interval. A total transfer deadline would
// incorrectly fail large RAW files on slower camera Wi-Fi links.
type idleTimeoutBody struct {
	body      io.ReadCloser
	cancel    context.CancelFunc
	timeout   time.Duration
	url       string
	ctx       context.Context
	keepalive func(context.Context)
	release   func()

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool
	released bool
	lastTick int64
}

func (body *idleTimeoutBody) Read(buffer []byte) (int, error) {
	body.mu.Lock()
	if body.closed {
		body.mu.Unlock()
		return 0, errors.New("media response body is closed")
	}
	if body.timedOut {
		body.mu.Unlock()
		body.releaseGate()
		return 0, fmt.Errorf("%w for %s", ErrMediaStalled, body.timeout)
	}
	body.armLocked()
	body.mu.Unlock()

	count, err := body.body.Read(buffer)

	body.mu.Lock()
	if body.timer != nil {
		body.timer.Stop()
		body.timer = nil
	}
	timedOut := body.timedOut
	keepalive := body.keepalive
	ctx := body.ctx
	tick := int64(0)
	if keepalive != nil && count > 0 && !timedOut {
		// Match C5/a: compare whole wall-clock seconds and fire once per
		// second, synchronously, so reads pause while getstate is in flight.
		if second := time.Now().Unix(); second != body.lastTick {
			body.lastTick = second
			tick = second
		}
	}
	body.mu.Unlock()
	if tick != 0 {
		keepalive(ctx)
	}
	if err != nil && timedOut {
		body.releaseGate()
		return count, fmt.Errorf("%w for %s: %v", ErrMediaStalled, body.timeout, err)
	}
	if err != nil {
		body.releaseGate()
	}
	return count, err
}

func (body *idleTimeoutBody) Close() error {
	body.mu.Lock()
	if body.closed {
		body.mu.Unlock()
		return nil
	}
	body.closed = true
	if body.timer != nil {
		body.timer.Stop()
		body.timer = nil
	}
	body.mu.Unlock()

	err := body.body.Close()
	body.cancel()
	body.releaseGate()
	return err
}

func (body *idleTimeoutBody) releaseGate() {
	body.mu.Lock()
	if body.released || body.release == nil {
		body.mu.Unlock()
		return
	}
	body.released = true
	release := body.release
	body.mu.Unlock()
	release()
}

func (body *idleTimeoutBody) armLocked() {
	if body.timeout <= 0 {
		return
	}
	if body.timer != nil {
		body.timer.Stop()
	}
	body.timer = time.AfterFunc(body.timeout, func() {
		body.mu.Lock()
		if body.closed {
			body.mu.Unlock()
			return
		}
		body.timedOut = true
		body.mu.Unlock()
		DefaultLogHub().Warn("media", "媒体传输停滞，正在中止", map[string]string{
			"url":     body.url,
			"timeout": body.timeout.String(),
		})
		body.cancel()
	})
}
