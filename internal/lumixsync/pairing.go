package lumixsync

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultClientName is the ASCII device name shown on the camera during pairing.
	// LUMIX req_acc_e encodes 1 byte per character (matching LUMIX Sync N5/o.b) and does not support Chinese/UTF-8.
	DefaultClientName = "fnos-sync"
	clientIDPrefix    = "4D454930-0100-1000-8001-"
	// defaultPairingKey matches LUMIX Sync N5/o.b(): when key == 0, -1875740628 (0x9032782C) is used.
	defaultPairingKey uint32 = 0x9032782C
	accctrlMaxRetries        = 5
)

var (
	ErrUserRefused      = errors.New("camera user refused pairing")
	ErrOthersRequesting = errors.New("another device is requesting pairing with the camera")
	ErrPairingRejected  = errors.New("camera rejected pairing")
	ErrUnsupported      = errors.New("camera does not support encrypted pairing")
	ErrCameraBusy       = errors.New("camera is busy")
)

// CameraResultError preserves the exact <result> value returned by cam.cgi so
// callers can log and classify errors such as err_critical or err_busy.
type CameraResultError struct {
	Operation string
	Result    string
}

func (err *CameraResultError) Error() string {
	operation := strings.TrimSpace(err.Operation)
	if operation == "" {
		operation = "request"
	}
	result := strings.TrimSpace(err.Result)
	if result == "" {
		return "camera rejected " + operation
	}
	return "camera rejected " + operation + ": " + result
}

func (err *CameraResultError) Is(target error) bool {
	return target == ErrCameraBusy && strings.EqualFold(strings.TrimSpace(err.Result), "err_busy")
}

// CameraResult extracts the exact camera <result> value from an error chain.
func CameraResult(err error) string {
	var resultErr *CameraResultError
	if errors.As(err, &resultErr) {
		return strings.TrimSpace(resultErr.Result)
	}
	return ""
}

type PairingMode int

const (
	PairingModeAuto PairingMode = iota
	PairingModeEncrypted
	PairingModeLegacy
)

type Client struct {
	base       *url.URL
	http       *http.Client
	retryDelay time.Duration
	io         *CameraIO
}

func NewClient(base string, transport *http.Client) (*Client, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, errors.New("camera address must be an HTTP origin")
	}
	if transport == nil {
		transport = &http.Client{Timeout: 6 * time.Second}
	}
	client := *transport
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = *WithTracing(&client, "cam.cgi")
	return &Client{base: parsed, http: &client, retryDelay: time.Second}, nil
}

// SetCameraIO installs the per-camera request coordinator shared by all camera
// control, UPnP, and media clients.
func (client *Client) SetCameraIO(io *CameraIO) {
	client.io = io
}

func NewClientID() (string, error) {
	var seed [6]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return "", err
	}
	return clientIDPrefix + strings.ToUpper(hex.EncodeToString(seed[:])), nil
}

func encodeValue(value string, key uint32) string {
	if key == 0 {
		key = defaultPairingKey
	}
	data := []byte(value)
	for len(data)%4 != 0 {
		data = append(data, 0xff)
	}
	result := make([]byte, len(data))
	for offset := 0; offset < len(data); offset += 4 {
		binary.LittleEndian.PutUint32(result[offset:offset+4], binary.BigEndian.Uint32(data[offset:offset+4])^key)
	}
	return hex.EncodeToString(result)
}

// encodeLegacyName reproduces LUMIX Sync N5/l.d0() RFC 3986 percent-encoding for legacy req_acc.
func encodeLegacyName(value string) string {
	var builder strings.Builder
	for _, b := range []byte(value) {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' || b == '~' {
			builder.WriteByte(b)
		} else {
			fmt.Fprintf(&builder, "%%%02X", b)
		}
	}
	return builder.String()
}

type Pairing struct {
	client      *Client
	mode        PairingMode
	key         uint32
	id          string
	name        string
	encodedID   string
	encodedName string
	cameraName  string
}

type PairingResult struct {
	State      string
	Message    string
	Session    string
	CameraName string
	Mode       string
}

func validateIdentity(id, name string) error {
	if !strings.HasPrefix(id, clientIDPrefix) || len(id) != len(clientIDPrefix)+12 {
		return errors.New("invalid client ID")
	}
	if _, err := hex.DecodeString(id[len(clientIDPrefix):]); err != nil {
		return errors.New("invalid client ID")
	}
	if name == "" || len(name) > 64 {
		return errors.New("invalid client name")
	}
	for _, char := range name {
		if char < 0x20 || char > 0x7e {
			return errors.New("client name must be printable ASCII")
		}
	}
	return nil
}

func parseXMLResult(body string) (string, bool) {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "<") {
		return "", false
	}
	var reply struct {
		Result string `xml:"result"`
	}
	if err := xml.Unmarshal([]byte(trimmed), &reply); err != nil {
		return "", false
	}
	result := strings.TrimSpace(reply.Result)
	if result == "" {
		return "", false
	}
	return result, true
}

func (client *Client) requestPairingKey(ctx context.Context) (uint32, error) {
	delay := client.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for attempt := 0; attempt < accctrlMaxRetries; attempt++ {
		body, err := client.get(ctx, "mode=accctrl&type=req_acc_g", "")
		if err != nil {
			return 0, err
		}
		if xmlRes, ok := parseXMLResult(body); ok {
			if strings.EqualFold(xmlRes, "err_busy") || strings.EqualFold(xmlRes, "err_reject") {
				if attempt+1 < accctrlMaxRetries {
					select {
					case <-ctx.Done():
						return 0, ctx.Err()
					case <-time.After(delay):
						continue
					}
				}
				return 0, errors.New("camera is busy during pairing key negotiation")
			}
			if strings.EqualFold(xmlRes, "err_non_support") {
				return 0, ErrUnsupported
			}
			return 0, errors.New("camera did not provide a pairing key")
		}
		fields := strings.Split(strings.TrimSpace(body), ",")
		if len(fields) < 2 || !strings.EqualFold(strings.TrimSpace(fields[0]), "ok") {
			if len(fields) >= 1 && strings.EqualFold(strings.TrimSpace(fields[0]), "err_non_support") {
				return 0, ErrUnsupported
			}
			return 0, errors.New("camera did not provide a pairing key")
		}
		key, err := strconv.ParseUint(strings.TrimSpace(fields[1]), 16, 32)
		if err != nil {
			return 0, errors.New("invalid camera pairing key")
		}
		RegisterSecret(strings.TrimSpace(fields[1]))
		return uint32(key), nil
	}
	return 0, errors.New("camera did not provide a pairing key")
}

func (client *Client) Begin(ctx context.Context, id, name, cameraName string) (*Pairing, error) {
	return client.beginWithMode(ctx, id, name, cameraName, PairingModeAuto)
}

func (client *Client) BeginForDevice(ctx context.Context, id, name string, device Device) (*Pairing, error) {
	mode := PairingModeAuto
	if strings.TrimSpace(device.Capability) != "" {
		if device.SupportsEncryptedPairing() {
			mode = PairingModeEncrypted
		} else {
			mode = PairingModeLegacy
		}
	}
	return client.beginWithMode(ctx, id, name, device.Name, mode)
}

func (client *Client) beginWithMode(ctx context.Context, id, name, cameraName string, mode PairingMode) (*Pairing, error) {
	if err := validateIdentity(id, name); err != nil {
		return nil, err
	}
	if mode == PairingModeLegacy {
		return &Pairing{
			client:      client,
			mode:        PairingModeLegacy,
			id:          id,
			name:        name,
			encodedID:   id,
			encodedName: encodeLegacyName(name),
			cameraName:  cameraName,
		}, nil
	}
	key, err := client.requestPairingKey(ctx)
	if err != nil {
		if mode == PairingModeAuto && errors.Is(err, ErrUnsupported) {
			return &Pairing{
				client:      client,
				mode:        PairingModeLegacy,
				id:          id,
				name:        name,
				encodedID:   id,
				encodedName: encodeLegacyName(name),
				cameraName:  cameraName,
			}, nil
		}
		return nil, err
	}
	// Matches LUMIX Sync service/c.u(): req_acc_e encrypts the raw device name (NOT URL-encoded).
	return &Pairing{
		client:      client,
		mode:        PairingModeEncrypted,
		key:         key,
		id:          id,
		name:        name,
		encodedID:   encodeValue(id, key),
		encodedName: encodeValue(name, key),
		cameraName:  cameraName,
	}, nil
}

func normalizePairingFields(response, cameraName string) []string {
	fields := strings.Split(strings.TrimSpace(response), ",")
	if len(fields) < 4 || cameraName == "" || strings.EqualFold(fields[1], cameraName) {
		return fields
	}
	name := fields[1]
	for index := 2; index < len(fields)-2; index++ {
		name += "," + fields[index]
		if strings.EqualFold(name, cameraName) {
			normalized := []string{fields[0], name, fields[index+1], fields[index+2]}
			if index+3 < len(fields) {
				normalized = append(normalized, fields[index+3])
			}
			return normalized
		}
	}
	return fields
}

func (pairing *Pairing) Poll(ctx context.Context) (PairingResult, error) {
	reqType := "req_acc_e"
	if pairing.mode == PairingModeLegacy {
		reqType = "req_acc"
	}
	rawQuery := fmt.Sprintf("mode=accctrl&type=%s&value=%s&value2=%s", reqType, pairing.encodedID, pairing.encodedName)
	body, err := pairing.client.get(ctx, rawQuery, "")
	if err != nil {
		return PairingResult{}, err
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return PairingResult{}, errors.New("camera returned an empty pairing response")
	}
	if xmlRes, ok := parseXMLResult(trimmed); ok {
		if strings.EqualFold(xmlRes, "err_busy") {
			return PairingResult{State: "pending"}, nil
		}
		return PairingResult{}, ErrPairingRejected
	}
	fields := normalizePairingFields(trimmed, pairing.cameraName)
	switch strings.ToLower(strings.TrimSpace(fields[0])) {
	case "ok":
		var session, camName, camMode string
		switch {
		case len(fields) >= 5:
			camName = strings.TrimSpace(fields[1])
			camMode = strings.TrimSpace(fields[2])
			session = strings.TrimSpace(fields[4])
			if session == "" {
				return PairingResult{}, errors.New("camera returned an empty session")
			}
		case len(fields) == 4:
			// Matches LUMIX Sync service/c.T(): older cameras return 4 fields without a session token.
			camName = strings.TrimSpace(fields[1])
			camMode = strings.TrimSpace(fields[2])
		case len(fields) == 2:
			session = strings.TrimSpace(fields[1])
			if session == "" {
				return PairingResult{}, errors.New("camera returned an empty session")
			}
		default:
			return PairingResult{}, errors.New("camera returned an invalid pairing response")
		}
		// The session token is a credential: mask it everywhere in the diagnostic log.
		RegisterSecret(session)
		return PairingResult{
			State:      "connected",
			Session:    session,
			CameraName: camName,
			Mode:       camMode,
		}, nil
	case "ok_under_research":
		if len(fields) < 2 {
			return PairingResult{}, errors.New("camera returned an invalid confirmation response")
		}
		return PairingResult{State: "awaiting_confirmation", Message: strings.TrimSpace(fields[1])}, nil
	case "ok_under_research_no_msg":
		return PairingResult{State: "pending"}, nil
	case "err_user_refused":
		return PairingResult{}, ErrUserRefused
	case "err_others_requesting":
		return PairingResult{}, ErrOthersRequesting
	default:
		return PairingResult{}, ErrPairingRejected
	}
}

// Cancel sends req_acc_can matching LUMIX Sync service/c.c(str), dismissing any pending confirmation dialog on the camera.
func (pairing *Pairing) Cancel(ctx context.Context) error {
	if pairing == nil || pairing.client == nil || pairing.encodedID == "" {
		return nil
	}
	rawQuery := fmt.Sprintf("mode=accctrl&type=req_acc_can&value=%s", pairing.encodedID)
	_, err := pairing.client.get(ctx, rawQuery, "")
	return err
}

func (client *Client) GetState(ctx context.Context, session string) (string, error) {
	return client.getState(ctx, session)
}

// GetStateQuiet performs the same request without per-request cam.cgi trace
// logs. It is used for keepalives; callers must log failures themselves.
func (client *Client) GetStateQuiet(ctx context.Context, session string) (string, error) {
	return client.getState(withQuietCameraRequest(ctx), session)
}

// TryGetStateQuiet skips the request instead of waiting when another camera
// operation currently owns the I/O coordinator.
func (client *Client) TryGetStateQuiet(ctx context.Context, session string) (string, error) {
	var body string
	err := client.io.TryDo(ctx, func(lockedCtx context.Context) error {
		var stateErr error
		body, stateErr = client.getState(withQuietCameraRequest(lockedCtx), session)
		return stateErr
	})
	return body, err
}

func (client *Client) getState(ctx context.Context, session string) (string, error) {
	if strings.ContainsAny(session, "\r\n") {
		return "", errors.New("invalid session")
	}
	body, err := client.get(ctx, "mode=getstate", session)
	if err != nil {
		return "", err
	}
	var state struct {
		Result string `xml:"result"`
	}
	if xml.Unmarshal([]byte(body), &state) != nil {
		return "", errors.New("invalid camera state response")
	}
	result := strings.TrimSpace(state.Result)
	switch {
	case strings.EqualFold(result, "ok"):
		return body, nil
	case strings.EqualFold(result, "err_busy"):
		return body, &CameraResultError{Operation: "state request", Result: result}
	case result != "":
		return body, &CameraResultError{Operation: "state request", Result: result}
	default:
		return "", errors.New("camera rejected state request")
	}
}

func (client *Client) GetCapability(ctx context.Context, session string) (string, error) {
	if strings.ContainsAny(session, "\r\n") {
		return "", errors.New("invalid session")
	}
	body, err := client.get(ctx, "mode=getinfo&type=capability", session)
	if err != nil {
		return "", err
	}
	var reply struct {
		Result string `xml:"result"`
	}
	if xml.Unmarshal([]byte(body), &reply) != nil {
		return "", errors.New("camera rejected capability request")
	}
	result := strings.TrimSpace(reply.Result)
	if !strings.EqualFold(result, "ok") {
		if result != "" {
			return body, &CameraResultError{Operation: "capability request", Result: result}
		}
		return "", errors.New("camera rejected capability request")
	}
	return body, nil
}

func (client *Client) EnterPlayback(ctx context.Context, session string) error {
	if session == "" || strings.ContainsAny(session, "\r\n") {
		return errors.New("invalid session")
	}
	return client.enterPlayback(ctx, session)
}

func (client *Client) enterPlayback(ctx context.Context, session string) error {
	if strings.ContainsAny(session, "\r\n") {
		return errors.New("invalid session")
	}
	delay := client.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for attempt := 0; attempt < accctrlMaxRetries; attempt++ {
		body, err := client.get(ctx, "mode=camcmd&value=playmode", session)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isTransientCameraTransportError(err) && attempt+1 < accctrlMaxRetries {
				if waitErr := waitRetry(ctx, delay); waitErr != nil {
					return waitErr
				}
				continue
			}
			return err
		}
		var reply struct {
			Result string `xml:"result"`
		}
		if xml.Unmarshal([]byte(body), &reply) != nil {
			return errors.New("camera rejected playback mode")
		}
		res := strings.TrimSpace(reply.Result)
		if strings.EqualFold(res, "ok") || strings.EqualFold(res, "wifi_reset") {
			return nil
		}
		retryable := strings.EqualFold(res, "err_busy") || strings.EqualFold(res, "err_reject")
		if retryable && attempt+1 < accctrlMaxRetries {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
				continue
			}
		}
		if res != "" {
			return &CameraResultError{Operation: "playback mode", Result: res}
		}
		return errors.New("camera rejected playback mode")
	}
	return errors.New("camera busy entering playback mode")
}

type ContentInfo struct {
	Total           int
	CurrentPosition int
	Busy            bool
}

// GetContentInfo calls GET /cam.cgi?mode=get_content_info (matching LUMIX Sync B5/a.z()).
func (client *Client) GetContentInfo(ctx context.Context, session, objectID string) (ContentInfo, error) {
	if strings.ContainsAny(session, "\r\n") {
		return ContentInfo{}, errors.New("invalid session")
	}
	rawQuery := "mode=get_content_info"
	if objectID != "" && objectID != "0" {
		rawQuery += "&value=" + url.QueryEscape(objectID)
	}
	body, err := client.get(ctx, rawQuery, session)
	if err != nil {
		return ContentInfo{}, err
	}
	var reply struct {
		Result          string `xml:"result"`
		TotalContent    string `xml:"total_content_number"`
		CurrentPosition string `xml:"current_position"`
	}
	if xml.Unmarshal([]byte(body), &reply) != nil {
		return ContentInfo{}, errors.New("invalid content info response")
	}
	res := strings.TrimSpace(reply.Result)
	if strings.EqualFold(res, "err_busy") {
		return ContentInfo{Total: -1, Busy: true}, nil
	}
	if !strings.EqualFold(res, "ok") {
		if strings.EqualFold(res, "err_non_support") || strings.EqualFold(res, "err_param") {
			return ContentInfo{}, ErrUnsupported
		}
		if strings.EqualFold(res, "err_db") {
			return ContentInfo{}, &CameraResultError{Operation: "media database", Result: res}
		}
		if res != "" {
			return ContentInfo{}, &CameraResultError{Operation: "content info", Result: res}
		}
		return ContentInfo{}, errors.New("camera content info failed")
	}
	totalText := strings.TrimSpace(reply.TotalContent)
	if totalText == "" || totalText == "4294967295" || totalText == "-1" {
		return ContentInfo{Total: -1, Busy: true}, nil
	}
	total, err := strconv.Atoi(totalText)
	if err != nil || total < 0 {
		return ContentInfo{Total: -1, Busy: true}, nil
	}
	pos := -1
	if posText := strings.TrimSpace(reply.CurrentPosition); posText != "" {
		if parsed, convErr := strconv.Atoi(posText); convErr == nil {
			pos = parsed
		}
	}
	return ContentInfo{Total: total, CurrentPosition: pos, Busy: false}, nil
}

// EnsurePlaybackReady mirrors LUMIX Sync A5/a.l():
// 1) mode=camcmd&value=playmode, 2) getstate retry/stabilization,
// 3) poll mode=get_content_info until media DB is ready.
func (client *Client) EnsurePlaybackReady(ctx context.Context, session string) error {
	if err := client.enterPlayback(ctx, session); err != nil {
		return err
	}
	// A5/a.l() calls B5/a.F(null, 3, 10) immediately after playmode. The camera
	// can still be transitioning from rec mode, so issuing get_content_info
	// without this state handshake can produce err_critical.
	if err := client.WaitForState(ctx, session); err != nil {
		return err
	}
	delay := client.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	// Poll get_content_info until total_content_number is populated (matches A5/a.java:1002-1020).
	const maxInfoAttempts = 15
	criticalAttempts := 0
	for attempt := 0; attempt < maxInfoAttempts; attempt++ {
		info, err := client.GetContentInfo(ctx, session, "")
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				return nil
			}
			// A short err_critical window can still occur while the media
			// service finishes the rec -> play transition. Retry briefly, but
			// preserve and return the real camera result after that.
			if strings.EqualFold(CameraResult(err), "err_critical") && criticalAttempts+1 < 3 && attempt+1 < maxInfoAttempts {
				criticalAttempts++
				if waitErr := waitRetry(ctx, delay); waitErr != nil {
					return waitErr
				}
				continue
			}
			if isTransientCameraTransportError(err) && attempt+1 < maxInfoAttempts {
				if waitErr := waitRetry(ctx, delay); waitErr != nil {
					return waitErr
				}
				continue
			}
			return err
		}
		if !info.Busy {
			return nil
		}
		if attempt+1 < maxInfoAttempts {
			if waitErr := waitRetry(ctx, delay); waitErr != nil {
				return waitErr
			}
		}
	}
	return errors.New("camera media database did not become ready in time")
}

// WaitForState mirrors LUMIX Sync B5/a.F(): retry transient state replies so a
// just-paired or just-switched camera has time to finish its mode transition.
func (client *Client) WaitForState(ctx context.Context, session string) error {
	const maxAttempts = 3
	delay := client.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if _, err := client.GetState(ctx, session); err == nil {
			return nil
		} else {
			lastErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
			transitioning := errors.Is(err, ErrCameraBusy) ||
				strings.EqualFold(CameraResult(err), "err_critical") ||
				isTransientCameraTransportError(err)
			if !transitioning || attempt+1 >= maxAttempts {
				return err
			}
		}
		if waitErr := waitRetry(ctx, delay); waitErr != nil {
			return waitErr
		}
	}
	return lastErr
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func isTransientCameraTransportError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(DescribeError(err))
	return strings.Contains(lower, "camera request failed") ||
		strings.Contains(lower, "invalid camera response")
}

func (client *Client) get(ctx context.Context, rawQuery string, session string) (string, error) {
	var body string
	err := client.io.Do(ctx, func(lockedCtx context.Context) error {
		var getErr error
		body, getErr = client.getLocked(lockedCtx, rawQuery, session)
		return getErr
	})
	return body, err
}

func (client *Client) getLocked(ctx context.Context, rawQuery string, session string) (string, error) {
	endpoint := *client.base
	endpoint.Path = "/cam.cgi"
	endpoint.RawQuery = rawQuery
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		if !isQuietCameraRequest(ctx) {
			DefaultLogHub().Error("cam.cgi", "无法构造相机请求", map[string]string{
				"base":  redactURL(client.base.String()),
				"query": redactSensitiveParams(rawQuery),
				"error": DescribeError(err),
			})
		}
		return "", errors.New("cannot create camera request")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	setCameraSessionHeader(request, session)
	quiet := isQuietCameraRequest(ctx)
	if !quiet {
		DefaultLogHub().Debug("cam.cgi", "发起相机控制请求", map[string]string{
			"url":          redactURL(endpoint.String()),
			"query":        redactSensitiveParams(rawQuery),
			"hasSession":   boolText(session != ""),
			"sessionBytes": intText(int64(len(session))),
		})
	}
	response, err := client.http.Do(request)
	if err != nil {
		if !quiet {
			DefaultLogHub().Error("cam.cgi", "相机请求失败", map[string]string{
				"url":     redactURL(endpoint.String()),
				"query":   redactSensitiveParams(rawQuery),
				"elapsed": "see transport log",
				"error":   DescribeNetError(err),
				"ctx":     DescribeError(ctx.Err()),
			})
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("camera request failed: %w", ctxErr)
		}
		return "", fmt.Errorf("camera request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if !quiet {
			DefaultLogHub().Warn("cam.cgi", "相机返回非 200 状态", map[string]string{
				"url":    redactURL(endpoint.String()),
				"query":  redactSensitiveParams(rawQuery),
				"status": response.Status,
			})
		}
		return "", fmt.Errorf("camera returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(body) > 65536 {
		if !quiet {
			DefaultLogHub().Warn("cam.cgi", "相机响应读取失败或超长", map[string]string{
				"url":   redactURL(endpoint.String()),
				"query": redactSensitiveParams(rawQuery),
				"error": DescribeError(err),
				"bytes": intText(int64(len(body))),
			})
		}
		return "", errors.New("invalid camera response")
	}
	if !quiet {
		DefaultLogHub().Debug("cam.cgi", "相机响应内容", map[string]string{
			"query": redactSensitiveParams(rawQuery),
			"bytes": intText(int64(len(body))),
			"body":  SanitizeBody(string(body), 400),
		})
	}
	return string(body), nil
}

// setCameraSessionHeader preserves the camera's expected header spelling.
// net/http canonicalizes Header.Set("X-SESSION_ID", ...) to "X-Session_id";
// the camera firmware is not consistently case-insensitive about this header.
func setCameraSessionHeader(request *http.Request, session string) {
	if session != "" {
		request.Header["X-SESSION_ID"] = []string{session}
	}
}
