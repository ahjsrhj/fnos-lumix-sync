package lumixsync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type MediaClient struct {
	address net.IP
	client  *http.Client
	session string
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
	return &MediaClient{address: address, client: &copyClient, session: session}, nil
}

func (client *MediaClient) Open(ctx context.Context, rawURL string) (*http.Response, error) {
	endpoint, err := client.parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, errors.New("invalid media request")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	if client.session != "" {
		request.Header.Set("X-SESSION_ID", client.session)
	}
	response, err := client.client.Do(request)
	if err != nil {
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
		DefaultLogHub().Warn("media", "媒体下载返回非 200", map[string]string{
			"url":    redactURL(endpoint.String()),
			"status": response.Status,
		})
		return nil, fmt.Errorf("camera media returned HTTP %d", response.StatusCode)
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
