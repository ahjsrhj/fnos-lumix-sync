package lumixsync

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

type Device struct {
	Address string
	UDN     string
	Name    string
	Model   string
}

type deviceDescription struct {
	Device struct {
		UDN          string `xml:"UDN"`
		Name         string `xml:"friendlyName"`
		Model        string `xml:"modelName"`
		Manufacturer string `xml:"manufacturer"`
	} `xml:"device"`
}

func ProbeDevice(ctx context.Context, endpoint string, httpClient *http.Client) (Device, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Device{}, errors.New("invalid device description endpoint")
	}
	request.Header.Set("User-Agent", "LUMIX Sync")
	response, err := httpClient.Do(request)
	if err != nil {
		return Device{}, errors.New("device description unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Device{}, errors.New("device description unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(body) > 65536 {
		return Device{}, errors.New("invalid device description")
	}
	var description deviceDescription
	if xml.Unmarshal(body, &description) != nil {
		return Device{}, errors.New("invalid device description")
	}
	device := description.Device
	if !strings.HasPrefix(device.UDN, "uuid:") || len(device.UDN) <= len("uuid:") || (!strings.Contains(strings.ToLower(device.Manufacturer), "panasonic") && !strings.Contains(strings.ToLower(device.Model), "lumix")) {
		return Device{}, errors.New("not a recognized LUMIX device")
	}
	return Device{UDN: strings.TrimPrefix(device.UDN, "uuid:"), Name: device.Name, Model: device.Model}, nil
}

func Discover(ctx context.Context) ([]Device, error) {
	connection, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return nil, errors.New("cannot start LAN discovery")
	}
	defer connection.Close()
	message := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: ssdp:all\r\n\r\n"
	if _, err := connection.WriteToUDP([]byte(message), &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}); err != nil {
		return nil, errors.New("cannot send LAN discovery")
	}
	deadline := time.Now().Add(3 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	addresses := make(map[string]bool)
	buffer := make([]byte, 8192)
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			break
		}
		readDeadline := time.Now().Add(200 * time.Millisecond)
		if readDeadline.After(deadline) {
			readDeadline = deadline
		}
		_ = connection.SetReadDeadline(readDeadline)
		length, address, err := connection.ReadFromUDP(buffer)
		if err != nil {
			if networkError, ok := err.(net.Error); ok && networkError.Timeout() {
				continue
			}
			return nil, errors.New("LAN discovery receive failed")
		}
		if !strings.HasPrefix(string(buffer[:length]), "HTTP/1.1 200 ") {
			continue
		}
		ip := address.IP.To4()
		if ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
			addresses[ip.String()] = true
		}
		if len(addresses) >= 128 {
			break
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	httpClient := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	devices := make([]Device, 0)
	for address := range addresses {
		device, err := ProbeDevice(ctx, fmt.Sprintf("http://%s:60606/Lumix/Server0/ddd", address), httpClient)
		if err == nil {
			device.Address = address
			devices = append(devices, device)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return devices, nil
}
