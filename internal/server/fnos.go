package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultFnosOpenAPISocket = "/var/run/trim_open_gateway_apiscope.socket"
	defaultFnosAppName       = "lumixsync"
)

// GatewayUser captures the trusted user headers forwarded by the fnOS unified gateway.
type GatewayUser struct {
	UID      int    `json:"uid"`
	IsAdmin  bool   `json:"isAdmin"`
	Username string `json:"username,omitempty"`
	Present  bool   `json:"present"`
}

func gatewayUserFromRequest(request *http.Request) GatewayUser {
	if request == nil {
		return GatewayUser{}
	}
	rawUID := strings.TrimSpace(request.Header.Get("X-Trim-Userid"))
	rawAdmin := strings.TrimSpace(request.Header.Get("X-Trim-Isadmin"))
	rawUser := strings.TrimSpace(request.Header.Get("X-Trim-Username"))
	if rawUID == "" && rawAdmin == "" && rawUser == "" {
		return GatewayUser{}
	}
	uid, _ := strconv.Atoi(rawUID)
	return GatewayUser{
		UID:      uid,
		IsAdmin:  strings.EqualFold(rawAdmin, "true") || rawAdmin == "1",
		Username: rawUser,
		Present:  true,
	}
}

type fnosFileACL struct {
	Path      string `json:"path"`
	Readable  bool   `json:"readable"`
	Writable  bool   `json:"writable"`
	Deletable bool   `json:"deletable"`
}

type fnosOpenAPI struct {
	socketPath string
	envLookup  func(string) string
	httpClient *http.Client
	reqSeq     uint64
}

func newFnosOpenAPI(socketPath string) *fnosOpenAPI {
	if socketPath == "" {
		socketPath = defaultFnosOpenAPISocket
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socketPath)
			},
			DisableKeepAlives: true,
		},
	}
	return &fnosOpenAPI{
		socketPath: socketPath,
		envLookup:  os.Getenv,
		httpClient: client,
	}
}

func (c *fnosOpenAPI) getenv(key string) string {
	if c == nil || c.envLookup == nil {
		return os.Getenv(key)
	}
	return c.envLookup(key)
}

func (c *fnosOpenAPI) appName() string {
	if name := strings.TrimSpace(c.getenv("TRIM_APPNAME")); name != "" {
		return name
	}
	return defaultFnosAppName
}

// apiToken always reads TRIM_API_TOKEN dynamically from the process environment without caching.
func (c *fnosOpenAPI) apiToken() string {
	return strings.TrimSpace(c.getenv("TRIM_API_TOKEN"))
}

func (c *fnosOpenAPI) inFnos(user GatewayUser) bool {
	if user.Present {
		return true
	}
	for _, key := range []string{
		"TRIM_API_TOKEN",
		"TRIM_APPNAME",
		"TRIM_PKGVAR",
		"TRIM_APPDEST",
		"TRIM_DATA_ACCESSIBLE_PATHS",
		"TRIM_DATA_SHARE_PATHS",
	} {
		if strings.TrimSpace(c.getenv(key)) != "" {
			return true
		}
	}
	return false
}

func (c *fnosOpenAPI) available() bool {
	if c == nil || c.socketPath == "" || c.apiToken() == "" {
		return false
	}
	info, err := os.Stat(c.socketPath)
	return err == nil && !info.IsDir()
}

type fnosAPIRequest struct {
	ReqID   string `json:"reqId"`
	Req     string `json:"req"`
	AppName string `json:"appName"`
	Data    any    `json:"data"`
}

type fnosAPIResponse struct {
	ReqID string          `json:"reqId"`
	Code  int             `json:"code"`
	Msg   string          `json:"msg"`
	Data  json.RawMessage `json:"data"`
}

func (c *fnosOpenAPI) call(ctx context.Context, reqName string, payload any, out any) error {
	if !c.available() {
		return errors.New("fnOS Open API is unavailable")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	seq := atomic.AddUint64(&c.reqSeq, 1)
	body, err := json.Marshal(fnosAPIRequest{
		ReqID:   fmt.Sprintf("lumixsync-%d-%d", time.Now().UnixMilli(), seq),
		Req:     reqName,
		AppName: c.appName(),
		Data:    payload,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/api/v1/trimapp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiToken())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var envelope fnosAPIResponse
	if err := json.Unmarshal(raw, &envelope); err != nil {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("fnOS API %s HTTP %d", reqName, resp.StatusCode)
		}
		return fmt.Errorf("decode fnOS API %s response: %w", reqName, err)
	}
	if resp.StatusCode != http.StatusOK || envelope.Code != 0 {
		msg := strings.TrimSpace(envelope.Msg)
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("fnOS API %s failed (http=%d code=%d): %s", reqName, resp.StatusCode, envelope.Code, msg)
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return fmt.Errorf("decode fnOS API %s data: %w", reqName, err)
		}
	}
	return nil
}

func (c *fnosOpenAPI) GetSharedAccessibleFolders(ctx context.Context) ([]string, error) {
	var data struct {
		Paths []string `json:"paths"`
	}
	if err := c.call(ctx, "trim.file.getSharedAccessibleFolders", map[string]any{}, &data); err != nil {
		return nil, err
	}
	return data.Paths, nil
}

func (c *fnosOpenAPI) GetUserAccessibleFolders(ctx context.Context, uid int) ([]string, error) {
	if uid <= 0 {
		return nil, nil
	}
	var data struct {
		Paths []string `json:"paths"`
	}
	if err := c.call(ctx, "trim.file.getUserAccessibleFolders", map[string]any{"uid": uid}, &data); err != nil {
		return nil, err
	}
	return data.Paths, nil
}

func (c *fnosOpenAPI) CheckUserACL(ctx context.Context, uid int, paths []string) (map[string]fnosFileACL, error) {
	if uid <= 0 || len(paths) == 0 {
		return nil, nil
	}
	result := make(map[string]fnosFileACL, len(paths))
	const chunkSize = 50
	for start := 0; start < len(paths); start += chunkSize {
		end := start + chunkSize
		if end > len(paths) {
			end = len(paths)
		}
		var items []fnosFileACL
		err := c.call(ctx, "trim.file.checkUserACL", map[string]any{
			"uid":  uid,
			"path": paths[start:end],
		}, &items)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.Path != "" {
				result[item.Path] = item
			}
		}
	}
	return result, nil
}

func (c *fnosOpenAPI) ConvertPath(ctx context.Context, paths []string, language string) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(language) == "" {
		language = "zh-CN"
	}
	result := make(map[string]string, len(paths))
	const chunkSize = 50
	for start := 0; start < len(paths); start += chunkSize {
		end := start + chunkSize
		if end > len(paths) {
			end = len(paths)
		}
		var data struct {
			Status int `json:"status"`
			Result []struct {
				Path         string `json:"path"`
				SemanticPath string `json:"semanticPath"`
			} `json:"result"`
		}
		err := c.call(ctx, "trim.file.convertPath", map[string]any{
			"path":     paths[start:end],
			"language": language,
		}, &data)
		if err != nil {
			return nil, err
		}
		for _, item := range data.Result {
			if item.Path != "" && strings.TrimSpace(item.SemanticPath) != "" {
				result[item.Path] = item.SemanticPath
			}
		}
	}
	return result, nil
}
