package lumixsync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeDevice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("User-Agent") != "LUMIX Sync" {
			t.Error("missing user agent")
		}
		fmt.Fprint(response, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device><manufacturer>Panasonic</manufacturer><modelName>DC-S9</modelName><friendlyName>Camera</friendlyName><UDN>uuid:abc</UDN></device></root>`)
	}))
	defer server.Close()
	device, err := ProbeDevice(context.Background(), server.URL, server.Client())
	if err != nil || device.UDN != "abc" || device.Model != "DC-S9" {
		t.Fatalf("unexpected device: %+v %v", device, err)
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
