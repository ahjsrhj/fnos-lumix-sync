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
	"strconv"
	"strings"
	"sync"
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

func extractTestXMLInt(body, tag string) int {
	open := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	i := strings.Index(body, open)
	j := strings.Index(body, closeTag)
	if i < 0 || j <= i {
		return 0
	}
	v, _ := strconv.Atoi(body[i+len(open) : j])
	return v
}

func TestIncrementalSyncScansNewestFirstAndStopsAtAnchor(t *testing.T) {
	var base string
	type photoSpec struct {
		id      string
		jpgName string
		rawName string
		jpgData string
		rawData string
	}
	all := make([]photoSpec, 10)
	for i := range all {
		n := i + 1
		all[i] = photoSpec{
			id:      fmt.Sprintf("item-%d", n),
			jpgName: fmt.Sprintf("P10000%02d.JPG", n),
			rawName: fmt.Sprintf("P10000%02d.RW2", n),
			jpgData: fmt.Sprintf("jpg-%02d", n),
			rawData: fmt.Sprintf("raw-%02d", n),
		}
	}
	var mu sync.Mutex
	var browseStarts []int
	var downloaded []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/Server0/CDS_control":
			bodyBytes, _ := io.ReadAll(request.Body)
			body := string(bodyBytes)
			start := extractTestXMLInt(body, "StartingIndex")
			count := extractTestXMLInt(body, "RequestedCount")
			mu.Lock()
			browseStarts = append(browseStarts, start)
			mu.Unlock()
			end := start + count
			if end > len(all) {
				end = len(all)
			}
			var didl strings.Builder
			didl.WriteString(`<DIDL-Lite>`)
			for _, p := range all[start:end] {
				fmt.Fprintf(&didl, `<item id="%s"><res protocolInfo="x;CAM_ORG;OriginalFileName='%s'" size="%d">%s/dl/%s</res><res protocolInfo="x;CAM_RAW;OriginalFileName='%s'" size="%d">%s/dl/%s</res></item>`,
					p.id, p.jpgName, len(p.jpgData), base, p.jpgName, p.rawName, len(p.rawData), base, p.rawName)
			}
			didl.WriteString(`</DIDL-Lite>`)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl.String()))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String(), end-start, len(all))
		case strings.HasPrefix(request.URL.Path, "/dl/"):
			name := strings.TrimPrefix(request.URL.Path, "/dl/")
			mu.Lock()
			downloaded = append(downloaded, name)
			mu.Unlock()
			for _, p := range all {
				if p.jpgName == name {
					fmt.Fprint(response, p.jpgData)
					return
				}
				if p.rawName == name {
					fmt.Fprint(response, p.rawData)
					return
				}
			}
			http.NotFound(response, request)
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	base = server.URL
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	gallery, _ := lumixsync.NewGalleryClient(server.URL, server.Client())
	media, _ := lumixsync.NewMediaClient(ip, "session", server.Client())

	root := t.TempDir()
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	// Local has P1000008.JPG only (missing P1000008.RW2, and older P1..P7 not present locally).
	if err := os.WriteFile(filepath.Join(targetDir, all[7].jpgName), []byte(all[7].jpgData), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := syncengine.OpenStore(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := &Source{Gallery: gallery, Media: media, ObjectID: "0", IncludeRAW: true}
	engine, err := syncengine.New(source, store, syncengine.Config{
		CameraID:    "test-camera",
		TargetDir:   targetDir,
		PageSize:    2,
		Concurrency: 1,
		Mode:        syncengine.ModeIncremental,
	})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Expect P1000008.RW2 (missing sibling of anchor) + P9 (JPG+RAW) + P10 (JPG+RAW) = 5 files, in chronological order.
	wantOrder := []string{"P1000008.RW2", "P1000009.JPG", "P1000009.RW2", "P1000010.JPG", "P1000010.RW2"}
	if progress.Discovered != len(wantOrder) || progress.Completed != len(wantOrder) || progress.Failed != 0 {
		t.Fatalf("unexpected incremental progress: %+v", progress)
	}
	if strings.Join(downloaded, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("unexpected download order: got %v, want %v", downloaded, wantOrder)
	}
	// Ensure reverse scan stopped at page containing item-8 (starts should only be probe=0, page 8..9, page 6..7).
	for _, start := range browseStarts {
		if start != 0 && start < 6 {
			t.Fatalf("reverse incremental scan fetched older pages unnecessarily: starts=%v", browseStarts)
		}
	}
}

func TestIncrementalSyncNestedContainersStopsBeforeOlderFolder(t *testing.T) {
	var base string
	var mu sync.Mutex
	var visited []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/Server0/CDS_control":
			bodyBytes, _ := io.ReadAll(request.Body)
			body := string(bodyBytes)
			var objID string
			if i := strings.Index(body, "<ObjectID>"); i >= 0 {
				rest := body[i+len("<ObjectID>"):]
				if j := strings.Index(rest, "</ObjectID>"); j >= 0 {
					objID = rest[:j]
				}
			}
			mu.Lock()
			visited = append(visited, objID)
			mu.Unlock()
			start := extractTestXMLInt(body, "StartingIndex")
			count := extractTestXMLInt(body, "RequestedCount")
			var entries []string
			switch objID {
			case "0":
				entries = []string{`<container id="folder-old"/>`, `<container id="folder-new"/>`}
			case "folder-old":
				entries = []string{fmt.Sprintf(`<item id="p1"><res protocolInfo="x;CAM_ORG;OriginalFileName='P1.JPG'" size="2">%s/p1</res></item>`, base)}
			case "folder-new":
				entries = []string{
					fmt.Sprintf(`<item id="p2"><res protocolInfo="x;CAM_ORG;OriginalFileName='P2.JPG'" size="2">%s/p2</res></item>`, base),
					fmt.Sprintf(`<item id="p3"><res protocolInfo="x;CAM_ORG;OriginalFileName='P3.JPG'" size="2">%s/p3</res></item>`, base),
				}
			}
			end := start + count
			if end > len(entries) {
				end = len(entries)
			}
			didl := `<DIDL-Lite>` + strings.Join(entries[start:end], "") + `</DIDL-Lite>`
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String(), end-start, len(entries))
		case "/p3":
			fmt.Fprint(response, "p3")
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	base = server.URL
	ip, _, _ := net.SplitHostPort(server.Listener.Addr().String())
	gallery, _ := lumixsync.NewGalleryClient(server.URL, server.Client())
	media, _ := lumixsync.NewMediaClient(ip, "session", server.Client())

	root := t.TempDir()
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "P2.JPG"), []byte("p2"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := syncengine.OpenStore(filepath.Join(root, "state.json"))
	source := &Source{Gallery: gallery, Media: media, ObjectID: "0"}
	engine, err := syncengine.New(source, store, syncengine.Config{
		CameraID:  "test-camera",
		TargetDir: targetDir,
		Mode:      syncengine.ModeIncremental,
	})
	if err != nil {
		t.Fatal(err)
	}
	progress, err := engine.Sync(context.Background())
	if err != nil || progress.Discovered != 1 || progress.Completed != 1 {
		t.Fatalf("unexpected nested incremental result: %+v %v", progress, err)
	}
	for _, id := range visited {
		if id == "folder-old" {
			t.Fatalf("should not open folder-old after finding anchor in folder-new: visited=%v", visited)
		}
	}
}
