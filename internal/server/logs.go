package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
)

// handleLogs exposes the in-memory diagnostic log ring buffer.
//
//	GET    /api/logs?limit=<n>                                        newest page
//	GET    /api/logs?before=<seq>&limit=<n>                           older page
//	GET    /api/logs?after=<seq>&limit=<n>                            entries newer than seq
//	GET    /api/logs/stream                                            server-sent events
//	DELETE /api/logs                                                   clear buffer
func handleLogs(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	switch request.Method {
	case http.MethodGet, http.MethodHead:
		if strings.HasSuffix(request.URL.Path, "/stream") {
			streamLogs(response, request, runtime)
			return
		}
		query := request.URL.Query()
		after, _ := strconv.ParseUint(strings.TrimSpace(query.Get("after")), 10, 64)
		beforeValue := strings.TrimSpace(query.Get("before"))
		before, _ := strconv.ParseUint(beforeValue, 10, 64)
		limit, _ := strconv.Atoi(strings.TrimSpace(query.Get("limit")))
		if limit <= 0 || limit > 2000 {
			limit = 500
		}
		level := strings.ToLower(strings.TrimSpace(query.Get("level")))
		scope := strings.ToLower(strings.TrimSpace(query.Get("scope")))
		var entries []lumixsync.LogEntry
		hasMore := false
		switch {
		case beforeValue != "":
			entries, hasMore = runtime.logs.SnapshotBefore(before, limit)
		case after > 0:
			entries = runtime.logs.Snapshot(after, limit)
		default:
			entries, hasMore = runtime.logs.SnapshotBefore(0, limit)
		}
		filtered := make([]lumixsync.LogEntry, 0, len(entries))
		for _, entry := range entries {
			if level != "" && levelRank(entry.Level) < levelRank(level) {
				continue
			}
			if scope != "" && !strings.Contains(strings.ToLower(entry.Scope), scope) {
				continue
			}
			filtered = append(filtered, entry)
		}
		writeJSON(response, http.StatusOK, map[string]any{
			"entries":    filtered,
			"lastSeq":    runtime.logs.LastSeq(),
			"count":      len(filtered),
			"hasMore":    hasMore,
			"capacity":   4000,
			"serverTime": time.Now().UTC(),
		})
	case http.MethodDelete:
		if request.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			http.Error(response, "invalid request", http.StatusForbidden)
			return
		}
		runtime.logs.Clear()
		runtime.logs.Info("system", "日志已清空（由界面触发）", nil)
		writeJSON(response, http.StatusOK, map[string]any{"cleared": true, "lastSeq": runtime.logs.LastSeq()})
	default:
		methodNotAllowed(response, http.MethodGet, http.MethodHead, http.MethodDelete)
	}
}

func levelRank(level string) int {
	switch strings.ToLower(level) {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	case "error":
		return 3
	}
	return 1
}

// streamLogs pushes new entries as server-sent events; a heartbeat keeps proxies from closing the stream.
func streamLogs(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	flusher, ok := response.(http.Flusher)
	if !ok {
		http.Error(response, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	after, _ := strconv.ParseUint(strings.TrimSpace(request.URL.Query().Get("after")), 10, 64)
	response.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Connection", "keep-alive")
	response.Header().Set("X-Accel-Buffering", "no")
	response.WriteHeader(http.StatusOK)

	write := func(payload any) error {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(response, "data: %s\n\n", data); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	// Replay anything the client missed before switching to live mode.
	for _, entry := range runtime.logs.Snapshot(after, 500) {
		if err := write(entry); err != nil {
			return
		}
	}
	channel, unsubscribe := runtime.logs.Subscribe()
	defer unsubscribe()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case entry, open := <-channel:
			if !open {
				return
			}
			if entry.Seq <= after {
				continue
			}
			if err := write(entry); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(response, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// handleConnectionTest runs a full, verbose camera reachability check and records every step in the log.
func handleConnectionTest(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodPost {
		methodNotAllowed(response, http.MethodPost)
		return
	}
	if request.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		http.Error(response, "invalid request", http.StatusForbidden)
		return
	}
	summary := runtime.RunConnectionTest(request.Context())
	writeJSON(response, http.StatusOK, summary)
}

// ConnectionTestResult is the per-step outcome of a camera reachability check.
type ConnectionTestResult struct {
	Steps   []ConnectionTestStep `json:"steps"`
	OK      bool                 `json:"ok"`
	Summary string               `json:"summary"`
}

type ConnectionTestStep struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
	Elapsed string `json:"elapsed"`
}

// RunConnectionTest probes the network stack from the bottom up so the failing layer is obvious in the log.
func (runtime *Runtime) RunConnectionTest(ctx context.Context) ConnectionTestResult {
	hub := runtime.logs
	hub.Info("diagnostics", "===== 开始连接诊断 =====", nil)
	result := ConnectionTestResult{OK: true}
	add := func(name string, ok bool, detail string, started time.Time) {
		result.Steps = append(result.Steps, ConnectionTestStep{
			Name:    name,
			OK:      ok,
			Detail:  detail,
			Elapsed: time.Since(started).Round(time.Millisecond).String(),
		})
		if !ok {
			result.OK = false
		}
		level := lumixsync.LogInfo
		if !ok {
			level = lumixsync.LogError
		}
		hub.Log(level, "diagnostics", name+"："+boolLabel(ok), map[string]string{"detail": detail})
	}

	// 1. Local interfaces and routes.
	started := time.Now()
	interfaces, err := net.Interfaces()
	interfaceDetails := make([]string, 0, len(interfaces))
	upCount := 0
	for _, item := range interfaces {
		if item.Flags&net.FlagUp == 0 || item.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, addrErr := item.Addrs()
		if addrErr != nil {
			continue
		}
		list := make([]string, 0, len(addresses))
		for _, address := range addresses {
			if ipNet, ok := address.(*net.IPNet); ok && ipNet.IP.To4() != nil {
				list = append(list, ipNet.String())
			}
		}
		if len(list) == 0 {
			continue
		}
		upCount++
		interfaceDetails = append(interfaceDetails, item.Name+"="+strings.Join(list, ","))
	}
	hub.Info("diagnostics", "本机网络接口", map[string]string{
		"interfaces": strings.Join(interfaceDetails, " | "),
		"count":      strconv.Itoa(upCount),
		"error":      lumixsync.DescribeError(err),
	})
	add("本机网络接口", upCount > 0, fmt.Sprintf("%d 个可用 IPv4 接口：%s", upCount, strings.Join(interfaceDetails, " | ")), started)

	config := runtime.Config()
	address := strings.TrimSpace(config.CameraAddress)
	hub.Info("diagnostics", "当前配置", map[string]string{
		"cameraAddress":   lumixsync.SanitizeLogValue(address),
		"discoveryMethod": config.DiscoveryMethod,
		"targetSet":       fmt.Sprintf("%t", config.TargetDirectory != ""),
		"syncType":        config.SyncType,
		"concurrency":     strconv.Itoa(config.Concurrency),
		"pairingState":    runtime.PairingStatus().State,
	})

	if address == "" {
		add("相机地址", false, "未填写相机地址；将使用 SSDP 自动发现。", started)
	} else {
		host, port := splitAddress(address)
		// 2. DNS / literal IP.
		stepStart := time.Now()
		ips, lookupErr := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		if lookupErr != nil || len(ips) == 0 {
			add("解析相机地址", false, "无法解析 "+host+"："+lumixsync.DescribeNetError(lookupErr), stepStart)
		} else {
			texts := make([]string, 0, len(ips))
			for _, ip := range ips {
				texts = append(texts, ip.String())
			}
			add("解析相机地址", true, host+" → "+strings.Join(texts, ","), stepStart)
			// 3. TCP reachability on the ports the camera uses.
			ports := []int{port, 80, 60606}
			seen := map[int]bool{}
			for _, candidate := range ports {
				if candidate <= 0 || seen[candidate] {
					continue
				}
				seen[candidate] = true
				portStart := time.Now()
				dialer := net.Dialer{Timeout: 3 * time.Second}
				conn, dialErr := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(candidate)))
				if dialErr != nil {
					hub.Warn("diagnostics", "TCP 端口不可达", map[string]string{
						"target": net.JoinHostPort(host, strconv.Itoa(candidate)),
						"error":  lumixsync.DescribeNetError(dialErr),
					})
					add(fmt.Sprintf("TCP 端口 %d", candidate), false, lumixsync.DescribeNetError(dialErr), portStart)
					continue
				}
				local := ""
				remote := ""
				if conn.LocalAddr() != nil {
					local = conn.LocalAddr().String()
				}
				if conn.RemoteAddr() != nil {
					remote = conn.RemoteAddr().String()
				}
				conn.Close()
				hub.Info("diagnostics", "TCP 端口可达", map[string]string{
					"target": remote,
					"local":  local,
				})
				add(fmt.Sprintf("TCP 端口 %d", candidate), true, "已建立连接 "+remote+" ← "+local, portStart)
			}
		}
		// 4. Full DDD probe.
		probeStart := time.Now()
		device, probeErr := runtime.probeAddress(ctx, address)
		if probeErr != nil {
			add("读取相机设备描述 (DDD)", false, lumixsync.DescribeError(probeErr), probeStart)
		} else {
			add("读取相机设备描述 (DDD)", true, fmt.Sprintf("%s / %s，UDN=%s，能力=%s", device.Model, device.Name, device.UDN, device.Capability), probeStart)
		}
	}

	// 5. SSDP discovery, always attempted so multicast problems are visible.
	discoverStart := time.Now()
	devices, discoverErr := runtime.discover(ctx)
	switch {
	case discoverErr != nil:
		add("SSDP 局域网发现", false, lumixsync.DescribeError(discoverErr), discoverStart)
	case len(devices) == 0:
		add("SSDP 局域网发现", false, "3 秒内未收到任何相机响应（可能组播被隔离或相机未进入连接模式）", discoverStart)
	default:
		names := make([]string, 0, len(devices))
		for _, device := range devices {
			names = append(names, device.Address+" "+device.Model)
		}
		add("SSDP 局域网发现", true, fmt.Sprintf("发现 %d 台：%s", len(devices), strings.Join(names, "；")), discoverStart)
	}

	if result.OK {
		result.Summary = "网络与相机探测均正常；若仍无法配对，请查看日志中的配对阶段记录。"
	} else {
		result.Summary = "存在失败步骤，详情见上方步骤与日志。"
	}
	hub.Info("diagnostics", "===== 连接诊断结束 =====", map[string]string{"ok": boolLabel(result.OK), "summary": result.Summary})
	return result
}

func boolLabel(value bool) string {
	if value {
		return "成功"
	}
	return "失败"
}

func splitAddress(raw string) (string, int) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "http://"), "https://")
	if host, portText, err := net.SplitHostPort(trimmed); err == nil {
		if port, convErr := strconv.Atoi(portText); convErr == nil {
			return host, port
		}
	}
	return trimmed, 0
}
