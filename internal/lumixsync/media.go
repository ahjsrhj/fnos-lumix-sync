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

func (client *MediaClient) Open(ctx context.Context, rawURL string) (*http.Response, error) {
	endpoint, err := client.parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithCancel(ctx)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		cancel()
		return nil, errors.New("invalid media request")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	if client.session != "" {
		request.Header.Set("X-SESSION_ID", client.session)
	}
	response, err := client.client.Do(request)
	if err != nil {
		cancel()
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
		DefaultLogHub().Warn("media", "媒体下载返回非 200", map[string]string{
			"url":    redactURL(endpoint.String()),
			"status": response.Status,
		})
		return nil, fmt.Errorf("camera media returned HTTP %d", response.StatusCode)
	}
	response.Body = &idleTimeoutBody{
		body:    response.Body,
		cancel:  cancel,
		timeout: client.idleTimeout,
		url:     redactURL(endpoint.String()),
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
	body    io.ReadCloser
	cancel  context.CancelFunc
	timeout time.Duration
	url     string

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool
}

func (body *idleTimeoutBody) Read(buffer []byte) (int, error) {
	body.mu.Lock()
	if body.closed {
		body.mu.Unlock()
		return 0, errors.New("media response body is closed")
	}
	if body.timedOut {
		body.mu.Unlock()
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
	body.mu.Unlock()
	if err != nil && timedOut {
		return count, fmt.Errorf("%w for %s: %v", ErrMediaStalled, body.timeout, err)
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
	return err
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
