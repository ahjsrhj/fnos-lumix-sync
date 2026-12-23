package lumixsync

import (
	"io"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TracingTransport logs every camera HTTP exchange (DNS, TCP, TLS, status, timing, body preview).
// The redacted request line keeps the endpoint and mode/type parameters but masks session and pairing payloads.
type TracingTransport struct {
	Base  http.RoundTripper
	Scope string
	Hub   *LogHub
}

func (transport *TracingTransport) hub() *LogHub {
	if transport.Hub != nil {
		return transport.Hub
	}
	return DefaultLogHub()
}

func (transport *TracingTransport) scope() string {
	if strings.TrimSpace(transport.Scope) != "" {
		return transport.Scope
	}
	return "http"
}

func (transport *TracingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	base := transport.Base
	if base == nil {
		base = http.DefaultTransport
	}
	if isQuietCameraRequest(request.Context()) {
		return base.RoundTrip(request)
	}
	hub := transport.hub()
	scope := transport.scope()
	started := time.Now()
	var timings struct {
		dnsStart     time.Time
		dnsDone      time.Time
		connectStart time.Time
		connectDone  time.Time
		firstByte    time.Time
	}
	trace := &httptrace.ClientTrace{
		GetConn: func(hostPort string) {
			hub.Debug(scope, "→ 打开连接", map[string]string{"host": hostPort, "method": request.Method})
		},
		DNSStart: func(info httptrace.DNSStartInfo) {
			timings.dnsStart = time.Now()
			hub.Debug(scope, "DNS 查询开始", map[string]string{"host": info.Host})
		},
		DNSDone: func(info httptrace.DNSDoneInfo) {
			timings.dnsDone = time.Now()
			fields := map[string]string{"elapsed": time.Since(timings.dnsStart).Round(time.Microsecond).String()}
			if len(info.Addrs) > 0 {
				addresses := make([]string, 0, len(info.Addrs))
				for _, addr := range info.Addrs {
					addresses = append(addresses, addr.IP.String())
				}
				fields["addrs"] = strings.Join(addresses, ",")
			}
			if info.Err != nil {
				fields["error"] = DescribeNetError(info.Err)
				hub.Warn(scope, "DNS 查询失败", fields)
				return
			}
			hub.Debug(scope, "DNS 查询完成", fields)
		},
		ConnectStart: func(_, addr string) {
			timings.connectStart = time.Now()
			hub.Debug(scope, "TCP 连接开始", map[string]string{"addr": addr})
		},
		ConnectDone: func(_, addr string, err error) {
			timings.connectDone = time.Now()
			fields := map[string]string{"addr": addr, "elapsed": time.Since(timings.connectStart).Round(time.Microsecond).String()}
			if err != nil {
				fields["error"] = DescribeNetError(err)
				hub.Warn(scope, "TCP 连接失败", fields)
				return
			}
			hub.Debug(scope, "TCP 连接成功", fields)
		},
		GotConn: func(info httptrace.GotConnInfo) {
			fields := map[string]string{"reused": boolText(info.Reused)}
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				fields["remote"] = info.Conn.RemoteAddr().String()
				if info.Conn.LocalAddr() != nil {
					fields["local"] = info.Conn.LocalAddr().String()
				}
			}
			hub.Debug(scope, "已获取连接", fields)
		},
		GotFirstResponseByte: func() {
			timings.firstByte = time.Now()
			hub.Debug(scope, "收到响应首字节", map[string]string{"ttfb": time.Since(started).Round(time.Millisecond).String()})
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			fields := map[string]string{"elapsed": time.Since(started).Round(time.Millisecond).String()}
			if info.Err != nil {
				fields["error"] = DescribeNetError(info.Err)
				hub.Warn(scope, "请求写入失败", fields)
				return
			}
			hub.Debug(scope, "请求已发送", fields)
		},
	}
	traced := request.WithContext(httptrace.WithClientTrace(request.Context(), trace))

	hub.Info(scope, "→ 发送请求", map[string]string{
		"method": request.Method,
		"url":    redactURL(request.URL.String()),
		"query":  redactSensitiveParams(request.URL.RawQuery),
		"host":   request.URL.Host,
		"path":   request.URL.Path,
		"header": describeHeaders(request.Header),
	})

	response, err := base.RoundTrip(traced)
	if err != nil {
		fields := map[string]string{
			"method":  request.Method,
			"url":     redactURL(request.URL.String()),
			"elapsed": time.Since(started).Round(time.Millisecond).String(),
			"error":   DescribeNetError(err),
		}
		if ctxErr := request.Context().Err(); ctxErr != nil {
			fields["context"] = DescribeError(ctxErr)
		}
		hub.Error(scope, "✗ 请求失败（未收到响应）", fields)
		return nil, err
	}

	fields := map[string]string{
		"method":      request.Method,
		"url":         redactURL(request.URL.String()),
		"status":      response.Status,
		"elapsed":     time.Since(started).Round(time.Millisecond).String(),
		"contentType": response.Header.Get("Content-Type"),
		"length":      lengthText(response.ContentLength),
		"header":      describeHeaders(response.Header),
	}
	if !timings.firstByte.IsZero() {
		fields["ttfb"] = timings.firstByte.Sub(started).Round(time.Millisecond).String()
	}
	if !timings.dnsStart.IsZero() && !timings.dnsDone.IsZero() {
		fields["dns"] = timings.dnsDone.Sub(timings.dnsStart).Round(time.Millisecond).String()
	}
	if !timings.connectStart.IsZero() && !timings.connectDone.IsZero() {
		fields["tcp"] = timings.connectDone.Sub(timings.connectStart).Round(time.Millisecond).String()
	}
	if response.StatusCode >= 400 {
		hub.Warn(scope, "← 收到错误响应", fields)
	} else {
		hub.Info(scope, "← 收到响应", fields)
	}

	if response.Body != nil {
		response.Body = &loggingBody{
			ReadCloser: response.Body,
			hub:        hub,
			scope:      scope,
			url:        redactURL(request.URL.String()),
			status:     response.Status,
			started:    started,
			preview:    make([]byte, 0, 512),
		}
	}
	return response, nil
}

// loggingBody keeps a short preview of the response body and logs it when the body is closed.
type loggingBody struct {
	io.ReadCloser
	hub     *LogHub
	scope   string
	url     string
	status  string
	started time.Time
	preview []byte
	read    int64
	logged  bool
}

const maxBodyPreview = 512

func (body *loggingBody) Read(buffer []byte) (int, error) {
	count, err := body.ReadCloser.Read(buffer)
	if count > 0 {
		body.read += int64(count)
		if len(body.preview) < maxBodyPreview {
			limit := maxBodyPreview - len(body.preview)
			if limit > count {
				limit = count
			}
			body.preview = append(body.preview, buffer[:limit]...)
		}
	}
	return count, err
}

func (body *loggingBody) Close() error {
	err := body.ReadCloser.Close()
	if !body.logged {
		body.logged = true
		fields := map[string]string{
			"url":     body.url,
			"status":  body.status,
			"bytes":   intText(body.read),
			"elapsed": time.Since(body.started).Round(time.Millisecond).String(),
		}
		if preview := SanitizeBody(string(body.preview), maxBodyPreview); preview != "" {
			fields["body"] = preview
		}
		body.hub.Debug(body.scope, "响应体读取完成", fields)
	}
	return err
}

func describeHeaders(header http.Header) string {
	if len(header) == 0 {
		return ""
	}
	keys := make([]string, 0, len(header))
	for key := range header {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := strings.TrimSpace(strings.Join(header.Values(key), ","))
		if sensitiveKeyPattern.MatchString(key) {
			value = "[redacted]"
		}
		parts = append(parts, key+"="+SanitizeLogValue(value))
	}
	return strings.Join(parts, "; ")
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func lengthText(length int64) string {
	if length < 0 {
		return "unknown"
	}
	return strconv.FormatInt(length, 10)
}

func intText(value int64) string {
	return strconv.FormatInt(value, 10)
}

// WithTracing wraps a client so every request is traced into the hub.
func WithTracing(client *http.Client, scope string) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	copyClient := *client
	base := copyClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	if _, already := base.(*TracingTransport); already {
		return &copyClient
	}
	copyClient.Transport = &TracingTransport{Base: base, Scope: scope, Hub: DefaultLogHub()}
	return &copyClient
}
