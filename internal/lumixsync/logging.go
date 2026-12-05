package lumixsync

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// LogLevel classifies a log entry; higher levels are more severe.
type LogLevel int

const (
	LogDebug LogLevel = iota
	LogInfo
	LogWarn
	LogError
)

func (level LogLevel) String() string {
	switch level {
	case LogDebug:
		return "debug"
	case LogInfo:
		return "info"
	case LogWarn:
		return "warn"
	case LogError:
		return "error"
	}
	return "info"
}

// LogEntry is a single sanitized diagnostic line. Fields holds structured key/value pairs.
type LogEntry struct {
	Seq     uint64            `json:"seq"`
	Time    time.Time         `json:"time"`
	Level   string            `json:"level"`
	Scope   string            `json:"scope"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

const (
	defaultLogCapacity = 4000
	maxLogMessageLen   = 2000
	maxLogFieldLen     = 600
	maxLogFields       = 24
	minSecretLen       = 6
)

// secretRegistry holds runtime-discovered secrets (session tokens, pairing keys) that must never
// appear in any log message or field, even when embedded in an unexpected place.
var secretRegistry struct {
	sync.RWMutex
	values []string
}

// RegisterSecret marks a value as sensitive so every future log entry masks it.
func RegisterSecret(secret string) {
	trimmed := strings.TrimSpace(secret)
	if len(trimmed) < minSecretLen {
		return
	}
	secretRegistry.Lock()
	defer secretRegistry.Unlock()
	for _, existing := range secretRegistry.values {
		if existing == trimmed {
			return
		}
	}
	secretRegistry.values = append(secretRegistry.values, trimmed)
}

func maskRegisteredSecrets(value string) string {
	secretRegistry.RLock()
	secrets := make([]string, len(secretRegistry.values))
	copy(secrets, secretRegistry.values)
	secretRegistry.RUnlock()
	for _, secret := range secrets {
		value = strings.ReplaceAll(value, secret, "[redacted]")
	}
	return value
}

// LogHub is a bounded in-memory ring buffer of log entries plus a fan-out for live subscribers.
// Every message and field value passes through sanitizeLogText so camera credentials never reach the UI.
type LogHub struct {
	mu      sync.Mutex
	entries []LogEntry
	head    int
	count   int
	seq     uint64
	subs    map[int]chan LogEntry
	nextSub int
}

var defaultHub = NewLogHub(defaultLogCapacity)

// DefaultLogHub returns the process-wide hub used by the HTTP tracing helpers.
func DefaultLogHub() *LogHub { return defaultHub }

func NewLogHub(capacity int) *LogHub {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	return &LogHub{entries: make([]LogEntry, capacity), subs: make(map[int]chan LogEntry)}
}

func (hub *LogHub) Log(level LogLevel, scope, message string, fields map[string]string) {
	if hub == nil {
		return
	}
	entry := LogEntry{
		Time:    time.Now().UTC(),
		Level:   level.String(),
		Scope:   strings.TrimSpace(scope),
		Message: sanitizeLogText(message, maxLogMessageLen),
	}
	if len(fields) > 0 {
		entry.Fields = make(map[string]string, len(fields))
		for key, value := range fields {
			key = strings.TrimSpace(key)
			if key == "" || len(entry.Fields) >= maxLogFields {
				continue
			}
			entry.Fields[key] = sanitizeLogText(value, maxLogFieldLen)
		}
		if len(entry.Fields) == 0 {
			entry.Fields = nil
		}
	}

	hub.mu.Lock()
	hub.seq++
	entry.Seq = hub.seq
	if hub.count < len(hub.entries) {
		hub.entries[(hub.head+hub.count)%len(hub.entries)] = entry
		hub.count++
	} else {
		hub.entries[hub.head] = entry
		hub.head = (hub.head + 1) % len(hub.entries)
	}
	subs := make([]chan LogEntry, 0, len(hub.subs))
	for _, channel := range hub.subs {
		subs = append(subs, channel)
	}
	hub.mu.Unlock()

	for _, channel := range subs {
		select {
		case channel <- entry:
		default:
			// A slow subscriber simply misses entries; the ring buffer stays authoritative.
		}
	}
}

func (hub *LogHub) Debug(scope, message string, fields map[string]string) {
	hub.Log(LogDebug, scope, message, fields)
}

func (hub *LogHub) Info(scope, message string, fields map[string]string) {
	hub.Log(LogInfo, scope, message, fields)
}

func (hub *LogHub) Warn(scope, message string, fields map[string]string) {
	hub.Log(LogWarn, scope, message, fields)
}

func (hub *LogHub) Error(scope, message string, fields map[string]string) {
	hub.Log(LogError, scope, message, fields)
}

// Snapshot returns entries with Seq > after, oldest first, capped at limit.
func (hub *LogHub) Snapshot(after uint64, limit int) []LogEntry {
	if hub == nil {
		return nil
	}
	if limit <= 0 || limit > len(hub.entries) {
		limit = len(hub.entries)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	result := make([]LogEntry, 0, limit)
	for index := 0; index < hub.count && len(result) < limit; index++ {
		entry := hub.entries[(hub.head+index)%len(hub.entries)]
		if entry.Seq > after {
			result = append(result, entry)
		}
	}
	return result
}

// SnapshotBefore returns up to limit entries older than before, oldest first.
// A zero before value selects the newest entries currently in the buffer.
// The boolean reports whether even older entries remain available.
func (hub *LogHub) SnapshotBefore(before uint64, limit int) ([]LogEntry, bool) {
	if hub == nil {
		return nil, false
	}
	if limit <= 0 || limit > len(hub.entries) {
		limit = len(hub.entries)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()

	end := hub.count
	if before != 0 {
		end = 0
		for end < hub.count {
			entry := hub.entries[(hub.head+end)%len(hub.entries)]
			if entry.Seq >= before {
				break
			}
			end++
		}
	}
	start := end - limit
	if start < 0 {
		start = 0
	}
	result := make([]LogEntry, 0, end-start)
	for index := start; index < end; index++ {
		result = append(result, hub.entries[(hub.head+index)%len(hub.entries)])
	}
	return result, start > 0
}

// LastSeq returns the newest sequence number, or 0 when the buffer is empty.
func (hub *LogHub) LastSeq() uint64 {
	if hub == nil {
		return 0
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.seq
}

// Subscribe registers a live channel. The returned function unsubscribes and closes the channel.
func (hub *LogHub) Subscribe() (<-chan LogEntry, func()) {
	if hub == nil {
		return nil, func() {}
	}
	channel := make(chan LogEntry, 256)
	hub.mu.Lock()
	id := hub.nextSub
	hub.nextSub++
	hub.subs[id] = channel
	hub.mu.Unlock()
	var once sync.Once
	return channel, func() {
		once.Do(func() {
			hub.mu.Lock()
			if existing, ok := hub.subs[id]; ok {
				delete(hub.subs, id)
				close(existing)
			}
			hub.mu.Unlock()
		})
	}
}

func (hub *LogHub) Clear() {
	if hub == nil {
		return
	}
	hub.mu.Lock()
	hub.head, hub.count = 0, 0
	hub.mu.Unlock()
}

// AddSecret registers a runtime secret for redaction across all entries.
func (hub *LogHub) AddSecret(secret string) { RegisterSecret(secret) }

var (
	sensitiveKeyPattern = regexp.MustCompile(`(?i)(x-session_id|session_?id|session|token|value2|value|auth|password|passwd|secret)`)
	sensitiveHexPattern = regexp.MustCompile(`\b[0-9a-fA-F]{24,}\b`)
)

// SanitizeLogValue masks secrets and truncates a single log value.
func SanitizeLogValue(value string) string {
	return sanitizeLogText(value, maxLogFieldLen)
}

func sanitizeLogText(value string, limit int) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
	value = redactURLs(value)
	value = redactSensitiveParams(value)
	value = sensitiveHexPattern.ReplaceAllString(value, "[redacted]")
	value = maskRegisteredSecrets(value)
	value = strings.Join(strings.Fields(value), " ")
	if limit > 0 && len(value) > limit {
		value = value[:limit] + "…(truncated)"
	}
	return value
}

// redactURLs removes the query string (which carries pairing payloads and session tokens) and userinfo.
func redactURLs(value string) string {
	for _, scheme := range []string{"http://", "https://"} {
		for {
			start := strings.Index(value, scheme)
			if start < 0 {
				break
			}
			end := len(value)
			for index := start; index < len(value); index++ {
				if value[index] == ' ' || value[index] == '"' || value[index] == '\'' || value[index] == '<' || value[index] == '\n' {
					end = index
					break
				}
			}
			raw := value[start:end]
			redacted := redactURL(raw)
			value = value[:start] + redacted + value[end:]
			if redacted == raw {
				// Nothing changed; avoid looping forever on unparsable input.
				break
			}
		}
	}
	return value
}

func redactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		if index := strings.IndexAny(raw, "?#"); index >= 0 {
			return raw[:index] + "?[redacted]"
		}
		return raw
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if strings.Contains(raw, "?") {
		return parsed.String() + "?[redacted]"
	}
	return parsed.String()
}

func redactSensitiveParams(value string) string {
	parts := strings.Split(value, "&")
	changed := false
	for index, part := range parts {
		key := part
		if equal := strings.Index(part, "="); equal >= 0 {
			key = part[:equal]
		}
		trimmed := strings.TrimSpace(key)
		if trimmed == "" || !sensitiveKeyPattern.MatchString(trimmed) {
			continue
		}
		if equal := strings.Index(part, "="); equal >= 0 {
			parts[index] = part[:equal+1] + "[redacted]"
		} else {
			parts[index] = part + "=[redacted]"
		}
		changed = true
	}
	if !changed {
		return value
	}
	return strings.Join(parts, "&")
}

// DescribeError renders a network/HTTP error with its cause chain so failures are diagnosable.
func DescribeError(err error) string {
	if err == nil {
		return ""
	}
	parts := []string{err.Error()}
	seen := map[string]bool{parts[0]: true}
	for cause := unwrap(err); cause != nil; cause = unwrap(cause) {
		text := cause.Error()
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		parts = append(parts, text)
		if len(parts) >= 4 {
			break
		}
	}
	return strings.Join(parts, " <- ")
}

func unwrap(err error) error {
	type unwrapper interface{ Unwrap() error }
	if candidate, ok := err.(unwrapper); ok {
		return candidate.Unwrap()
	}
	return nil
}

// DescribeNetError classifies transport failures (DNS, refused, timeout, unreachable).
func DescribeNetError(err error) string {
	if err == nil {
		return ""
	}
	text := DescribeError(err)
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "no such host"):
		return "dns-failure: " + text
	case strings.Contains(lower, "connection refused"):
		return "connection-refused: " + text
	case strings.Contains(lower, "i/o timeout"), strings.Contains(lower, "timeout"), strings.Contains(lower, "deadline exceeded"):
		return "timeout: " + text
	case strings.Contains(lower, "no route to host"), strings.Contains(lower, "network is unreachable"), strings.Contains(lower, "host is unreachable"):
		return "unreachable: " + text
	case strings.Contains(lower, "connection reset"):
		return "connection-reset: " + text
	}
	return text
}

// SanitizeBody keeps a short, single-line preview of a camera response body.
func SanitizeBody(body string, limit int) string {
	if limit <= 0 {
		limit = 400
	}
	return sanitizeLogText(maskCameraReply(body), limit)
}

// maskCameraReply hides the credential fields of a cam.cgi comma reply.
// Camera replies look like "ok,<key>" (req_acc_g), "ok,<name>,<mode>,0,<session>" (req_acc_e)
// or "ok,<session>"; the trailing fields carry the pairing key or session token.
func maskCameraReply(body string) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || strings.HasPrefix(trimmed, "<") {
		return body
	}
	fields := strings.Split(trimmed, ",")
	if len(fields) < 2 || !strings.EqualFold(strings.TrimSpace(fields[0]), "ok") {
		return body
	}
	switch {
	case len(fields) == 2:
		fields[1] = "[redacted]"
	case len(fields) >= 5:
		for index := 4; index < len(fields); index++ {
			fields[index] = "[redacted]"
		}
	}
	return strings.Join(fields, ",")
}

// HostPort renders host:port for log fields without leaking anything else.
func HostPort(address string, port int) string {
	if port <= 0 {
		return address
	}
	return net.JoinHostPort(address, fmt.Sprintf("%d", port))
}
