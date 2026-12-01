package lumixsync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBrowsePage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/Server0/CDS_control" || request.Header.Get("SOAPAction") != "urn:schemas-upnp-org:service:ContentDirectory:1#Browse" || request.Header.Get("User-Agent") != "Panasonic MIL DLNA CP UPnP/1.0" || request.Header.Get("Accept-Charset") != "UTF-8" || request.Header.Get("X-SESSION_ID") != "" {
			t.Error("unexpected browse request")
		}
		body, _ := io.ReadAll(request.Body)
		if !strings.Contains(string(body), "<ObjectID>0&amp;1</ObjectID>") {
			t.Error("object ID was not escaped")
		}
		if !strings.Contains(string(body), "<pana:X_FromCP>LumixLink2.0</pana:X_FromCP>") {
			t.Error("missing Panasonic extension")
		}
		fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><Result>&lt;DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/"&gt;&lt;item id="photo"&gt;&lt;dc:title&gt;photo.jpg&lt;/dc:title&gt;&lt;res size="42"&gt;http://camera/photo&lt;/res&gt;&lt;/item&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></u:BrowseResponse></s:Body></s:Envelope>`)
	}))
	defer server.Close()
	client, err := NewGalleryClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	page, err := client.Browse(context.Background(), "0&1", 0, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "photo.jpg" || page.Items[0].Resources[0].Size != 42 {
		t.Fatalf("bad page: %+v %v", page, err)
	}
}

func TestBrowseRejectsMalformedPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, `<Envelope><Body><BrowseResponse><Result>&lt;DIDL-Lite/&gt;</Result><NumberReturned>2</NumberReturned><TotalMatches>2</TotalMatches></BrowseResponse></Body></Envelope>`)
	}))
	defer server.Close()
	client, _ := NewGalleryClient(server.URL, server.Client())
	if _, err := client.Browse(context.Background(), "0", 0, 10); err == nil {
		t.Fatal("accepted inconsistent page")
	}
	if _, err := client.Browse(context.Background(), "0", -1, 10); err == nil {
		t.Fatal("accepted negative page")
	}
}

func TestListChildrenAndRepeatedPages(t *testing.T) {
	duplicate := false
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		id := "one"
		if strings.Contains(string(body), "<StartingIndex>1</StartingIndex>") && !duplicate {
			id = "two"
		}
		fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>&lt;DIDL-Lite&gt;&lt;item id="%s"/&gt;&lt;/DIDL-Lite&gt;</Result><NumberReturned>1</NumberReturned><TotalMatches>2</TotalMatches></BrowseResponse></Body></Envelope>`, id)
	}))
	defer server.Close()
	client, _ := NewGalleryClient(server.URL, server.Client())
	page, err := client.ListChildren(context.Background(), "0", 1, 10)
	if err != nil || len(page.Items) != 2 || page.TotalMatches != 2 {
		t.Fatalf("bad pagination: %+v %v", page, err)
	}
	duplicate = true
	if _, err := client.ListChildren(context.Background(), "0", 1, 10); err == nil {
		t.Fatal("accepted duplicate page")
	}
	if _, err := client.ListChildren(context.Background(), "0", 1, 1); err == nil {
		t.Fatal("accepted excessive total")
	}
}

func TestDestroyObject(t *testing.T) {
	var failCode int
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/Server0/CDS_control" ||
			request.Header.Get("SOAPAction") != `"urn:schemas-upnp-org:service:ContentDirectory:1#DestroyObject"` ||
			request.Header.Get("User-Agent") != "Panasonic MIL DLNA CP UPnP/1.0" {
			t.Errorf("unexpected destroy request headers: path=%s soap=%s", request.URL.Path, request.Header.Get("SOAPAction"))
		}
		body, _ := io.ReadAll(request.Body)
		if !strings.Contains(string(body), "<ObjectID>item&amp;1</ObjectID>") {
			t.Errorf("object ID was not escaped: %s", string(body))
		}
		if failCode > 0 {
			response.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(response, `<s:Envelope><s:Body><s:Fault><detail><UPnPError><errorCode>%d</errorCode><errorDescription>Restricted object</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, failCode)
			return
		}
		fmt.Fprint(response, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:DestroyObjectResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"></u:DestroyObjectResponse></s:Body></s:Envelope>`)
	}))
	defer server.Close()
	client, err := NewGalleryClient(server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.DestroyObject(context.Background(), "item&1"); err != nil {
		t.Fatalf("destroy failed: %v", err)
	}
	failCode = 711
	err = client.DestroyObject(context.Background(), "item&1")
	if err == nil || !strings.Contains(err.Error(), "UPnP 711") {
		t.Fatalf("expected UPnP 711 error, got %v", err)
	}
	if err := client.DestroyObject(context.Background(), ""); err == nil {
		t.Fatal("accepted empty object ID")
	}
}
