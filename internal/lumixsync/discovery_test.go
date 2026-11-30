package lumixsync

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbeDevice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("User-Agent") != "LUMIX Sync" {
			t.Error("missing user agent")
		}
		fmt.Fprint(response, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device><manufacturer>Panasonic</manufacturer><modelName>DC-S9</modelName><modelNumber>DC-S9</modelNumber><friendlyName>Camera</friendlyName><UDN>uuid:abc</UDN><X_FirmVersion>2.01</X_FirmVersion><X_AdditionalFunction>CPRemoteView</X_AdditionalFunction><X_CamCapability>1</X_CamCapability><serviceList><service><serviceType>urn:schemas-upnp-org:service:ContentDirectory:1</serviceType><controlURL>/Server0/CDS_control</controlURL></service></serviceList></device></root>`)
	}))
	defer server.Close()
	device, err := ProbeDevice(context.Background(), server.URL, server.Client())
	if err != nil || device.UDN != "abc" || device.Model != "DC-S9" || device.FirmVersion != "2.01" || device.Capability != "1" || !device.SupportsEncryptedPairing() || device.ContentDirectory != "/Server0/CDS_control" {
		t.Fatalf("unexpected device: %+v %v", device, err)
	}
}

func TestProbeDeviceLegacyCapability(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, `<root><device><manufacturer>Panasonic</manufacturer><modelName>DMC-GH4</modelName><friendlyName>GH4</friendlyName><UDN>uuid:gh4</UDN><X_CamCapability>0</X_CamCapability></device></root>`)
	}))
	defer server.Close()
	device, err := ProbeDevice(context.Background(), server.URL, server.Client())
	if err != nil || device.SupportsEncryptedPairing() {
		t.Fatalf("expected legacy capability: %+v %v", device, err)
	}
}

func TestProbeRejectsOtherDevices(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, `<root><device><manufacturer>Other</manufacturer><UDN>uuid:abc</UDN></device></root>`)
	}))
	defer server.Close()
	if _, err := ProbeDevice(context.Background(), server.URL, server.Client()); err == nil {
		t.Fatal("accepted unrelated device")
	}
}

func TestProbeAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/Lumix/Server0/ddd" {
			http.NotFound(response, request)
			return
		}
		fmt.Fprint(response, `<root><device><manufacturer>Panasonic</manufacturer><modelName>DC-S9</modelName><friendlyName>S9-Manual</friendlyName><UDN>uuid:s9-manual</UDN><X_CamCapability>1</X_CamCapability></device></root>`)
	}))
	defer server.Close()

	addr := strings.TrimPrefix(server.URL, "http://")
	device, err := ProbeAddress(context.Background(), addr, server.Client())
	if err != nil || device.UDN != "s9-manual" || device.Name != "S9-Manual" || device.ControlOrigin() != server.URL || device.DLNAOrigin() != server.URL {
		t.Fatalf("unexpected probed address device: %+v %v", device, err)
	}
	if _, err := ProbeAddress(context.Background(), "http://user:pass@127.0.0.1", server.Client()); err == nil {
		t.Fatal("accepted credentials in manual address")
	}
	if _, err := ProbeAddress(context.Background(), "https://127.0.0.1", server.Client()); err == nil {
		t.Fatal("accepted non-HTTP scheme in manual address")
	}
}

func TestParseSSDPLocation(t *testing.T) {
	sender := net.ParseIP("192.168.1.50").To4()
	valid := []byte("HTTP/1.1 200 OK\r\nST: urn:schemas-upnp-org:device:MediaServer:1\r\nlocation: http://192.168.1.50:60606/Lumix/Server0/ddd\r\n\r\n")
	if got := parseSSDPLocation(valid, sender); got != "http://192.168.1.50:60606/Lumix/Server0/ddd" {
		t.Fatalf("unexpected location: %q", got)
	}
	foreign := []byte("HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.99:60606/Lumix/Server0/ddd\r\n\r\n")
	if got := parseSSDPLocation(foreign, sender); got != "" {
		t.Fatalf("accepted foreign host location: %q", got)
	}
	nonHTTP := []byte("HTTP/1.1 200 OK\r\nLOCATION: https://192.168.1.50:60606/ddd\r\n\r\n")
	if got := parseSSDPLocation(nonHTTP, sender); got != "" {
		t.Fatalf("accepted non-HTTP location: %q", got)
	}
}
