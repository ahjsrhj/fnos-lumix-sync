package syncsource

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

func TestMockGalleryDownloadAndDedup(t *testing.T) {
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/Server0/CDS_control":
			didl := fmt.Sprintf(`<DIDL-Lite><item id="photo"><res protocolInfo="x;CAM_ORG;OriginalFileName='photo.jpg'" size="4">%s/jpg</res><res protocolInfo="x;CAM_RAW;OriginalFileName='photo.rw2'" size="3">%s/raw</res></item></DIDL-Lite>`, base, base)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
		case "/jpg":
			fmt.Fprint(response, "jpeg")
		case "/raw":
			fmt.Fprint(response, "raw")
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	base = server.URL
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	gallery, _ := lumixsync.NewGalleryClient(server.URL, server.Client())
	media, _ := lumixsync.NewMediaClient(ip, "session", server.Client())
	source := &Source{Gallery: gallery, Media: media, ObjectID: "test-object", IncludeRAW: true}
	root := t.TempDir()
	store, err := syncengine.OpenStore(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	engine, err := syncengine.New(source, store, syncengine.Config{CameraID: "test-camera", TargetDir: filepath.Join(root, "photos")})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Completed != 2 {
		t.Fatalf("sync failed: %+v %v", progress, err)
	}
	for name, expected := range map[string]string{"photo.jpg": "jpeg", "photo.rw2": "raw"} {
		data, err := os.ReadFile(filepath.Join(root, "photos", name))
		if err != nil || string(data) != expected {
			t.Fatalf("invalid %s: %q %v", name, data, err)
		}
	}
	progress, err = engine.Sync(context.Background())
	if err != nil || progress.Skipped != 2 {
		t.Fatalf("dedup failed: %+v %v", progress, err)
	}
}

func TestOriginalName(t *testing.T) {
	if got := originalName("x;OriginalFileName='photo.jpg';other"); got != "photo.jpg" {
		t.Fatal(got)
	}
	if got := originalName("x;OriginalFileName='unclosed"); got != "" {
		t.Fatal(got)
	}
}

func TestNestedContainersAndCycles(t *testing.T) {
	cycle := false
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		data := new(strings.Builder)
		_, _ = io.Copy(data, request.Body)
		var didl string
		if strings.Contains(data.String(), "<ObjectID>root</ObjectID>") {
			didl = `<DIDL-Lite><container id="folder"/></DIDL-Lite>`
		} else if cycle {
			didl = `<DIDL-Lite><container id="root"/></DIDL-Lite>`
		} else {
			didl = `<DIDL-Lite><item id="image"><res protocolInfo="x;CAM_ORG;OriginalFileName='image.jpg'" size="4">http://127.0.0.1/image</res></item></DIDL-Lite>`
		}
		var escaped strings.Builder
		_ = xml.EscapeText(&escaped, []byte(didl))
		fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
	}))
	defer server.Close()
	gallery, _ := lumixsync.NewGalleryClient(server.URL, server.Client())
	media, _ := lumixsync.NewMediaClient("127.0.0.1", "", server.Client())
	source := &Source{Gallery: gallery, Media: media, ObjectID: "root", MaxEntries: 10}
	items, err := source.ListMedia(context.Background(), 10)
	if err != nil || len(items) != 1 || items[0].OriginalFileName != "image.jpg" {
		t.Fatalf("nested scan failed: %+v %v", items, err)
	}
	cycle = true
	if _, err := source.ListMedia(context.Background(), 10); err == nil {
		t.Fatal("accepted a cyclic hierarchy")
	}
	source.MaxEntries = 1
	if _, err := source.ListMedia(context.Background(), 10); err == nil {
		t.Fatal("ignored traversal limit")
	}
}

func TestRejectsUnsafeOrAmbiguousResourcesBeforeDownload(t *testing.T) {
	for _, resource := range []string{
		`<res protocolInfo="x;CAM_ORG;OriginalFileName='x.jpg'" size="4">http://192.0.2.1/x</res>`,
		`<res protocolInfo="x;CAM_RAW_JPG;OriginalFileName='x.jpg'" size="4">http://127.0.0.1/x</res>`,
		`<res protocolInfo="unknown" size="4">http://127.0.0.1/x</res>`,
		`<res protocolInfo="x;CAM_ORG;OriginalFileName='x.jpg'">http://127.0.0.1/x</res>`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(`<DIDL-Lite><item id="photo">`+resource+`</item></DIDL-Lite>`))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
		}))
		gallery, _ := lumixsync.NewGalleryClient(server.URL, server.Client())
		media, _ := lumixsync.NewMediaClient("127.0.0.1", "", server.Client())
		source := &Source{Gallery: gallery, Media: media, ObjectID: "root"}
		_, err := source.ListMedia(context.Background(), 10)
		server.Close()
		if err == nil {
			t.Fatal("accepted unsafe or ambiguous resource")
		}
	}
}
