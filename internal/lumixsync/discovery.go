package lumixsync

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	defaultControlPort = 80
	defaultDLNAPort    = 60606
	defaultDDDPath     = "/Lumix/Server0/ddd"
)

type Device struct {
	Address            string
	ControlPort        int
	DLNAPort           int
	UDN                string
	Name               string
	Model              string
	ModelNumber        string
	FirmVersion        string
	AdditionalFunction string
	Capability         string
	ContentDirectory   string
}

// SupportsEncryptedPairing matches LUMIX Sync q5/C2650c.i():
// X_CamCapability ending with "1" selects req_acc_g + req_acc_e;
// explicit non-"1" capability selects legacy req_acc.
// When Capability is absent, callers default to modern encrypted mode with fallback.
func (device Device) SupportsEncryptedPairing() bool {
	capValue := strings.TrimSpace(device.Capability)
	if capValue == "" {
		return true
	}
	return strings.HasSuffix(capValue, "1")
}

func (device Device) ControlOrigin() string {
	host, port, err := net.SplitHostPort(device.Address)
	if err == nil {
		return "http://" + net.JoinHostPort(host, port)
	}
	if device.ControlPort > 0 && device.ControlPort != defaultControlPort {
		return "http://" + net.JoinHostPort(device.Address, strconv.Itoa(device.ControlPort))
	}
	return "http://" + device.Address
}

func (device Device) DLNAOrigin() string {
	host := device.Address
	if splitHost, _, err := net.SplitHostPort(device.Address); err == nil {
		host = splitHost
	}
	port := device.DLNAPort
	if port <= 0 {
		port = defaultDLNAPort
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

func (device Device) Host() string {
	if host, _, err := net.SplitHostPort(device.Address); err == nil {
		return host
	}
	return device.Address
}

type deviceDescription struct {
	Device struct {
		UDN                string `xml:"UDN"`
		Name               string `xml:"friendlyName"`
		Model              string `xml:"modelName"`
		ModelNumber        string `xml:"modelNumber"`
		Manufacturer       string `xml:"manufacturer"`
		FirmVersion        string `xml:"X_FirmVersion"`
		AdditionalFunction string `xml:"X_AdditionalFunction"`
		Capability         string `xml:"X_CamCapability"`
		Services           []struct {
			ServiceType string `xml:"serviceType"`
			ControlURL  string `xml:"controlURL"`
		} `xml:"serviceList>service"`
	} `xml:"device"`
}

func ProbeDevice(ctx context.Context, endpoint string, httpClient *http.Client) (Device, error) {
	hub := DefaultLogHub()
	parsedEndpoint, err := url.Parse(endpoint)
	if err != nil || parsedEndpoint.Scheme != "http" || parsedEndpoint.Host == "" || parsedEndpoint.User != nil || parsedEndpoint.Fragment != "" {
		hub.Error("discovery", "设备描述地址无效", map[string]string{"endpoint": SanitizeLogValue(endpoint)})
		return Device{}, errors.New("invalid device description endpoint")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 3 * time.Second}
	}
	clientCopy := *httpClient
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	clientCopy = *WithTracing(&clientCopy, "discovery")
	hub.Info("discovery", "探测设备描述 (DDD)", map[string]string{
		"endpoint": redactURL(parsedEndpoint.String()),
		"host":     parsedEndpoint.Host,
		"path":     parsedEndpoint.Path,
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedEndpoint.String(), nil)
	if err != nil {
		hub.Error("discovery", "无法构造设备描述请求", map[string]string{"endpoint": redactURL(parsedEndpoint.String()), "error": DescribeError(err)})
		return Device{}, errors.New("invalid device description endpoint")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	started := time.Now()
	response, err := clientCopy.Do(request)
	if err != nil {
		hub.Error("discovery", "设备描述请求失败", map[string]string{
			"endpoint": redactURL(parsedEndpoint.String()),
			"elapsed":  time.Since(started).Round(time.Millisecond).String(),
			"error":    DescribeNetError(err),
			"ctx":      DescribeError(ctx.Err()),
		})
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Device{}, fmt.Errorf("device description unavailable: %w", ctxErr)
		}
		return Device{}, fmt.Errorf("device description unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		hub.Warn("discovery", "设备描述返回非 200", map[string]string{
			"endpoint": redactURL(parsedEndpoint.String()),
			"status":   response.Status,
			"elapsed":  time.Since(started).Round(time.Millisecond).String(),
		})
		return Device{}, errors.New("device description unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(body) > 65536 {
		hub.Warn("discovery", "设备描述读取失败或超长", map[string]string{
			"endpoint": redactURL(parsedEndpoint.String()),
			"bytes":    fmt.Sprintf("%d", len(body)),
			"error":    DescribeError(err),
		})
		return Device{}, errors.New("invalid device description")
	}
	var description deviceDescription
	if xml.Unmarshal(body, &description) != nil {
		hub.Warn("discovery", "设备描述 XML 解析失败", map[string]string{
			"endpoint": redactURL(parsedEndpoint.String()),
			"bytes":    fmt.Sprintf("%d", len(body)),
			"body":     SanitizeBody(string(body), 300),
		})
		return Device{}, errors.New("invalid device description")
	}
	device := description.Device
	if !strings.HasPrefix(device.UDN, "uuid:") || len(device.UDN) <= len("uuid:") || (!strings.Contains(strings.ToLower(device.Manufacturer), "panasonic") && !strings.Contains(strings.ToLower(device.Model), "lumix")) {
		hub.Warn("discovery", "响应不是可识别的 LUMIX 设备", map[string]string{
			"endpoint":     redactURL(parsedEndpoint.String()),
			"udn":          SanitizeLogValue(device.UDN),
			"friendlyName": SanitizeLogValue(device.Name),
			"modelName":    SanitizeLogValue(device.Model),
			"manufacturer": SanitizeLogValue(device.Manufacturer),
		})
		return Device{}, errors.New("not a recognized LUMIX device")
	}
	dlnaPort := defaultDLNAPort
	if portText := parsedEndpoint.Port(); portText != "" {
		if parsedPort, convErr := strconv.Atoi(portText); convErr == nil && parsedPort > 0 && parsedPort <= 65535 {
			dlnaPort = parsedPort
		}
	}
	contentDirectory := ""
	for _, service := range device.Services {
		if strings.Contains(strings.ToLower(service.ServiceType), "contentdirectory") {
			contentDirectory = strings.TrimSpace(service.ControlURL)
			break
		}
	}
	deviceResult := Device{
		DLNAPort:           dlnaPort,
		UDN:                strings.TrimSpace(strings.TrimPrefix(device.UDN, "uuid:")),
		Name:               strings.TrimSpace(device.Name),
		Model:              strings.TrimSpace(device.Model),
		ModelNumber:        strings.TrimSpace(device.ModelNumber),
		FirmVersion:        strings.TrimSpace(device.FirmVersion),
		AdditionalFunction: strings.TrimSpace(device.AdditionalFunction),
		Capability:         strings.TrimSpace(device.Capability),
		ContentDirectory:   contentDirectory,
	}
	hub.Info("discovery", "设备描述解析成功", map[string]string{
		"endpoint":      redactURL(parsedEndpoint.String()),
		"udn":           deviceResult.UDN,
		"friendlyName":  deviceResult.Name,
		"modelName":     deviceResult.Model,
		"modelNumber":   deviceResult.ModelNumber,
		"firmVersion":   deviceResult.FirmVersion,
		"capability":    deviceResult.Capability,
		"additional":    deviceResult.AdditionalFunction,
		"contentDir":    deviceResult.ContentDirectory,
		"dlnaPort":      fmt.Sprintf("%d", dlnaPort),
		"encryptedPair": boolText(deviceResult.SupportsEncryptedPairing()),
		"elapsed":       time.Since(started).Round(time.Millisecond).String(),
	})
	return deviceResult, nil
}

// ProbeAddress directly probes a known camera host/IP (matching LUMIX Sync B5/a.T()).
// For bare host/IP, it queries http://<host>:60606/Lumix/Server0/ddd and uses port 80 for cam.cgi.
// When an explicit port is supplied (e.g. local mock server host:port), that port is used for both DDD and cam.cgi.
func ProbeAddress(ctx context.Context, rawAddress string, httpClient *http.Client) (Device, error) {
	hub := DefaultLogHub()
	trimmed := strings.TrimSpace(rawAddress)
	if trimmed == "" {
		hub.Error("discovery", "相机地址为空", nil)
		return Device{}, errors.New("camera address is empty")
	}
	host := trimmed
	explicitPort := 0
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			hub.Error("discovery", "相机地址格式无效", map[string]string{"address": SanitizeLogValue(trimmed), "error": DescribeError(err)})
			return Device{}, errors.New("camera address must be an HTTP host or IP")
		}
		host = parsed.Hostname()
		if portText := parsed.Port(); portText != "" {
			port, err := strconv.Atoi(portText)
			if err != nil || port < 1 || port > 65535 {
				hub.Error("discovery", "相机端口无效", map[string]string{"address": SanitizeLogValue(trimmed), "port": SanitizeLogValue(portText)})
				return Device{}, errors.New("invalid camera port")
			}
			explicitPort = port
		}
	} else if splitHost, portText, err := net.SplitHostPort(trimmed); err == nil {
		port, convErr := strconv.Atoi(portText)
		if convErr != nil || port < 1 || port > 65535 || splitHost == "" {
			hub.Error("discovery", "相机地址端口无效", map[string]string{"address": SanitizeLogValue(trimmed), "port": SanitizeLogValue(portText)})
			return Device{}, errors.New("invalid camera address")
		}
		host = splitHost
		explicitPort = port
	} else if strings.ContainsAny(trimmed, "/?#@ \t\r\n") {
		hub.Error("discovery", "相机地址包含非法字符", map[string]string{"address": SanitizeLogValue(trimmed)})
		return Device{}, errors.New("invalid camera address")
	}
	dlnaPort := defaultDLNAPort
	controlPort := defaultControlPort
	if explicitPort > 0 {
		dlnaPort = explicitPort
		controlPort = explicitPort
	}
	endpoint := fmt.Sprintf("http://%s%s", net.JoinHostPort(host, strconv.Itoa(dlnaPort)), defaultDDDPath)
	hub.Info("discovery", "手动地址探测开始", map[string]string{
		"rawAddress":   SanitizeLogValue(trimmed),
		"host":         host,
		"ddEndpoint":   endpoint,
		"dlnaPort":     fmt.Sprintf("%d", dlnaPort),
		"controlPort":  fmt.Sprintf("%d", controlPort),
		"explicitPort": boolText(explicitPort > 0),
	})
	if ips, lookupErr := net.DefaultResolver.LookupIPAddr(ctx, host); lookupErr == nil && len(ips) > 0 {
		addresses := make([]string, 0, len(ips))
		for _, ip := range ips {
			addresses = append(addresses, ip.IP.String())
		}
		hub.Debug("discovery", "主机名解析", map[string]string{"host": host, "addrs": strings.Join(addresses, ",")})
	} else if lookupErr != nil {
		hub.Warn("discovery", "主机名解析失败", map[string]string{"host": host, "error": DescribeNetError(lookupErr)})
	}
	device, err := ProbeDevice(ctx, endpoint, httpClient)
	if err != nil {
		hub.Error("discovery", "手动地址探测失败", map[string]string{
			"host":     host,
			"endpoint": endpoint,
			"error":    DescribeError(err),
		})
		return Device{}, err
	}
	device.Address = host
	device.ControlPort = controlPort
	device.DLNAPort = dlnaPort
	hub.Info("discovery", "手动地址探测成功", map[string]string{
		"host":          host,
		"controlOrigin": device.ControlOrigin(),
		"dlnaOrigin":    device.DLNAOrigin(),
		"model":         device.Model,
		"udn":           device.UDN,
	})
	return device, nil
}

func parseSSDPLocation(packet []byte, senderIP net.IP) string {
	text := string(packet)
	if !strings.HasPrefix(text, "HTTP/1.1 200 ") && !strings.HasPrefix(text, "HTTP/1.0 200 ") {
		return ""
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < len("location:") || !strings.EqualFold(line[:len("location:")], "location:") {
			continue
		}
		raw := strings.TrimSpace(line[len("location:"):])
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return ""
		}
		hostIP := net.ParseIP(parsed.Hostname())
		if hostIP == nil || !hostIP.Equal(senderIP) {
			return ""
		}
		return parsed.String()
	}
	return ""
}

func Discover(ctx context.Context) ([]Device, error) {
	hub := DefaultLogHub()
	hub.Info("discovery", "SSDP 局域网发现开始", map[string]string{
		"multicast": "239.255.255.250:1900",
		"window":    "3s",
		"probes":    "MediaServer:1, ssdp:all",
	})
	connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		hub.Error("discovery", "无法监听 UDP 套接字（SSDP 发现无法启动）", map[string]string{"error": DescribeNetError(err)})
		return nil, errors.New("cannot start LAN discovery")
	}
	defer connection.Close()
	hub.Debug("discovery", "UDP 套接字已就绪", map[string]string{"local": connection.LocalAddr().String()})

	multicastAddr := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	// Send MediaServer:1 (matching LUMIX Sync DlnaWrapper.g) as well as ssdp:all for broad compatibility.
	probes := []string{
		"M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: urn:schemas-upnp-org:device:MediaServer:1\r\n\r\n",
		"M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: ssdp:all\r\n\r\n",
	}
	sendProbes := func() error {
		for index, message := range probes {
			if _, err := connection.WriteToUDP([]byte(message), multicastAddr); err != nil {
				hub.Error("discovery", "发送 SSDP M-SEARCH 失败", map[string]string{
					"probe": fmt.Sprintf("%d/%d", index+1, len(probes)),
					"error": DescribeNetError(err),
				})
				return errors.New("cannot send LAN discovery")
			}
			hub.Debug("discovery", "已发送 SSDP M-SEARCH", map[string]string{
				"probe": fmt.Sprintf("%d/%d", index+1, len(probes)),
				"bytes": fmt.Sprintf("%d", len(message)),
			})
		}
		return nil
	}
	if err := sendProbes(); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(3 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	retryAt := time.Now().Add(1 * time.Second)
	retried := false

	candidates := make(map[string][]string)
	addCandidate := func(ip, location string) {
		list := candidates[ip]
		if location == "" {
			if _, exists := candidates[ip]; !exists {
				candidates[ip] = nil
			}
			return
		}
		for _, existing := range list {
			if existing == location {
				return
			}
		}
		candidates[ip] = append(list, location)
	}

	buffer := make([]byte, 8192)
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		now := time.Now()
		if now.After(deadline) {
			break
		}
		if !retried && now.After(retryAt) {
			retried = true
			_ = sendProbes()
		}
		readDeadline := now.Add(200 * time.Millisecond)
		if readDeadline.After(deadline) {
			readDeadline = deadline
		}
		_ = connection.SetReadDeadline(readDeadline)
		length, address, err := connection.ReadFromUDP(buffer)
		if err != nil {
			if networkError, ok := err.(net.Error); ok && networkError.Timeout() {
				continue
			}
			hub.Error("discovery", "SSDP 接收失败", map[string]string{"error": DescribeNetError(err)})
			return nil, errors.New("LAN discovery receive failed")
		}
		packet := buffer[:length]
		if !strings.HasPrefix(string(packet), "HTTP/1.1 200 ") && !strings.HasPrefix(string(packet), "HTTP/1.0 200 ") {
			hub.Debug("discovery", "忽略非 SSDP 200 响应报文", map[string]string{
				"from":  address.String(),
				"bytes": fmt.Sprintf("%d", length),
				"head":  SanitizeBody(string(packet[:minInt(length, 80)]), 80),
			})
			continue
		}
		ip := address.IP.To4()
		if ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
			location := parseSSDPLocation(packet, ip)
			hub.Info("discovery", "收到 SSDP 响应", map[string]string{
				"from":     address.String(),
				"location": SanitizeLogValue(location),
				"bytes":    fmt.Sprintf("%d", length),
				"head":     SanitizeBody(string(packet[:minInt(length, 200)]), 200),
			})
			addCandidate(ip.String(), location)
		} else {
			hub.Debug("discovery", "忽略非局域网 SSDP 响应", map[string]string{"from": address.String()})
		}
		if len(candidates) >= 128 {
			hub.Warn("discovery", "候选设备过多，停止收集", map[string]string{"candidates": fmt.Sprintf("%d", len(candidates))})
			break
		}
	}
	if ctx.Err() != nil {
		hub.Warn("discovery", "SSDP 发现被取消", map[string]string{"error": DescribeError(ctx.Err()), "candidates": fmt.Sprintf("%d", len(candidates))})
		return nil, ctx.Err()
	}

	hub.Info("discovery", "SSDP 收集完成", map[string]string{"candidates": fmt.Sprintf("%d", len(candidates))})
	httpClient := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	devices := make([]Device, 0)
	seenUDN := make(map[string]bool)
	for address, locations := range candidates {
		defaultEndpoint := fmt.Sprintf("http://%s:%d%s", address, defaultDLNAPort, defaultDDDPath)
		endpoints := make([]string, 0, len(locations)+1)
		seenEndpoint := make(map[string]bool)
		for _, loc := range locations {
			if !seenEndpoint[loc] {
				seenEndpoint[loc] = true
				endpoints = append(endpoints, loc)
			}
		}
		if !seenEndpoint[defaultEndpoint] {
			endpoints = append(endpoints, defaultEndpoint)
		}
		for _, endpoint := range endpoints {
			device, err := ProbeDevice(ctx, endpoint, httpClient)
			if err == nil {
				udnKey := strings.ToLower(device.UDN)
				if !seenUDN[udnKey] {
					seenUDN[udnKey] = true
					device.Address = address
					device.ControlPort = defaultControlPort
					devices = append(devices, device)
				}
				hub.Info("discovery", "候选设备验证通过", map[string]string{
					"address":  address,
					"endpoint": redactURL(endpoint),
					"model":    device.Model,
					"udn":      device.UDN,
				})
				break
			}
			hub.Warn("discovery", "候选设备验证失败", map[string]string{
				"address":  address,
				"endpoint": redactURL(endpoint),
				"error":    DescribeError(err),
			})
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	hub.Info("discovery", "局域网发现结束", map[string]string{
		"candidates": fmt.Sprintf("%d", len(candidates)),
		"devices":    fmt.Sprintf("%d", len(devices)),
	})
	return devices, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
