package server

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

func TestGalleryBrowseAndThumbProxy(t *testing.T) {
	var baseURL string
	playSwitched := false
	cameraServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/cam.cgi":
			q := request.URL.Query()
			switch q.Get("mode") {
			case "camcmd":
				if q.Get("value") == "playmode" {
					playSwitched = true
					fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
					return
				}
			case "get_content_info":
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>1</total_content_number><current_position>0</current_position></camrply>")
				return
			}
			http.NotFound(response, request)
		case "/Server0/CDS_control":
			if !playSwitched {
				response.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(response, `<s:Envelope><s:Body><s:Fault><detail><UPnPError><errorCode>701</errorCode><errorDescription>No such object</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`)
				return
			}
			didl := fmt.Sprintf(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/"><item id="item-1"><dc:title>P1000001</dc:title><dc:date>2026-11-30T10:00:00</dc:date><upnp:class>object.item.imageItem</upnp:class><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/thumb.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_LRGTN">%s/preview.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P1000001.JPG'" size="4096">%s/org.jpg</res><res protocolInfo="http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='P1000001.RW2'" size="20480">%s/org.rw2</res></item></DIDL-Lite>`, baseURL, baseURL, baseURL, baseURL)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>1</NumberReturned><TotalMatches>1</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
		case "/thumb.jpg":
			response.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(response, "THUMB-BYTES")
		case "/preview.jpg":
			response.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(response, "PREVIEW-BYTES")
		default:
			http.NotFound(response, request)
		}
	}))
	defer cameraServer.Close()
	baseURL = cameraServer.URL

	host, portText, _ := net.SplitHostPort(cameraServer.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)

	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime.camera = &cameraSession{
		device: lumixsync.Device{
			Address:     host,
			ControlPort: port,
			DLNAPort:    port,
			UDN:         "camera-1",
			Name:        "S9-TEST",
		},
		token: "test-session",
	}
	runtime.pairing = PairingStatus{State: "paired", Paired: true, Connected: true, Camera: "S9-TEST"}

	handler := HandlerWithRuntime("test", runtime)

	// 1. Browse gallery
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=0&limit=30", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("gallery status %d: %s", rec.Code, rec.Body.String())
	}
	if !playSwitched {
		t.Fatal("expected gallery browse to automatically enter playmode")
	}
	var payload GalleryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode gallery: %v", err)
	}
	if payload.Total != 1 || len(payload.Items) != 1 {
		t.Fatalf("unexpected gallery payload: %+v", payload)
	}
	item := payload.Items[0]
	if item.ID != "item-1" || item.Title != "P1000001.JPG" || item.Size != 4096 || item.RawSize != 20480 || !item.HasThumb || !item.HasPreview {
		t.Fatalf("unexpected item: %+v", item)
	}
	// Ensure no raw camera URL leaked into JSON response.
	if strings.Contains(rec.Body.String(), baseURL) {
		t.Fatalf("camera URL leaked in gallery JSON: %s", rec.Body.String())
	}

	// 2. Fetch thumbnail via proxy
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-1&size=thumb", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "THUMB-BYTES" {
		t.Fatalf("thumb proxy failed: %d %q", rec.Code, rec.Body.String())
	}

	// 3. Fetch preview via proxy
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-1&size=preview", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "PREVIEW-BYTES" {
		t.Fatalf("preview proxy failed: %d %q", rec.Code, rec.Body.String())
	}

	// 4. Route /gallery serves SPA HTML
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gallery", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<script type="module" src="/ui/app.js"></script>`) {
		t.Fatalf("/gallery route failed: %d", rec.Code)
	}
}

func TestTaskStartWithSelectedItemsValidation(t *testing.T) {
	runtime := taskFixture(t)
	handler := HandlerWithRuntime("test", runtime)

	// Selected mode without itemIds is rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/task?action=start", bytes.NewBufferString(`{"mode":"selected","itemIds":[]}`))
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for empty selection, got %d", rec.Code)
	}
}

func TestGalleryNewestFirstAndOrientation(t *testing.T) {
	// Build a 16x8 landscape JPEG (width=16, height=8) so X-ROTATE_INFO=6 must produce an 8x16 portrait JPEG.
	landscape := image.NewRGBA(image.Rect(0, 0, 16, 8))
	landscape.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, landscape, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}

	var baseURL string
	allItems := []string{"item-1", "item-2", "item-3", "item-4", "item-5"}
	cameraServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/cam.cgi":
			q := request.URL.Query()
			switch q.Get("mode") {
			case "camcmd":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			case "get_content_info":
				fmt.Fprintf(response, "<camrply><result>ok</result><total_content_number>%d</total_content_number><current_position>0</current_position></camrply>", len(allItems))
			}
		case "/Server0/CDS_control":
			bodyBytes, _ := io.ReadAll(request.Body)
			body := string(bodyBytes)
			start := extractXMLInt(body, "StartingIndex")
			count := extractXMLInt(body, "RequestedCount")
			end := start + count
			if end > len(allItems) {
				end = len(allItems)
			}
			var didl strings.Builder
			didl.WriteString(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/">`)
			for _, id := range allItems[start:end] {
				fmt.Fprintf(&didl, `<item id="%s"><dc:title>%s</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/thumb/%s.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='%s.JPG'" size="1024">%s/org/%s.jpg</res></item>`, id, id, baseURL, id, id, baseURL, id)
			}
			didl.WriteString(`</DIDL-Lite>`)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl.String()))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String(), end-start, len(allItems))
		case "/thumb/item-5.jpg":
			response.Header().Set("Content-Type", "image/jpeg")
			response.Header().Set("X-ROTATE_INFO", "6")
			_, _ = response.Write(jpegBuf.Bytes())
		default:
			http.NotFound(response, request)
		}
	}))
	defer cameraServer.Close()
	baseURL = cameraServer.URL

	host, portText, _ := net.SplitHostPort(cameraServer.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	runtime, err := NewRuntime("test", filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime.camera = &cameraSession{
		device: lumixsync.Device{Address: host, ControlPort: port, DLNAPort: port, UDN: "cam-rot"},
		token:  "sess",
	}
	handler := HandlerWithRuntime("test", runtime)

	// Default order is desc (newest first): page 1 of size 2 => [item-5, item-4].
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=0&limit=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("gallery desc status %d: %s", rec.Code, rec.Body.String())
	}
	var payload GalleryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Order != "desc" || len(payload.Items) != 2 || payload.Items[0].ID != "item-5" || payload.Items[1].ID != "item-4" {
		t.Fatalf("unexpected desc page 1: %+v", payload)
	}

	// Last page of desc (start=4, limit=2) => [item-1].
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=4&limit=2&order=desc", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 1 || payload.Items[0].ID != "item-1" {
		t.Fatalf("unexpected desc last page: %+v", payload)
	}

	// Ascending order (start=0, limit=2) => [item-1, item-2].
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=0&limit=2&order=asc", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Order != "asc" || len(payload.Items) != 2 || payload.Items[0].ID != "item-1" || payload.Items[1].ID != "item-2" {
		t.Fatalf("unexpected asc page 1: %+v", payload)
	}

	// Thumbnail with X-ROTATE_INFO=6 must be rotated 90 CW from 16x8 -> 8x16 portrait.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-5&size=thumb", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("thumb status %d", rec.Code)
	}
	rotated, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode rotated thumb: %v", err)
	}
	if rotated.Bounds().Dx() != 8 || rotated.Bounds().Dy() != 16 {
		t.Fatalf("expected 8x16 portrait after X-ROTATE_INFO=6, got %dx%d", rotated.Bounds().Dx(), rotated.Bounds().Dy())
	}

	// Lookup cached gallery items for instant selected sync (no full-card scan needed).
	preloaded, ok := runtime.lookupCachedGalleryItems(runtime.pairRun, map[string]bool{"item-5": true})
	if !ok || len(preloaded) != 1 || preloaded[0].ID != "item-5" {
		t.Fatalf("expected cached item-5 for instant selected sync, got %+v ok=%v", preloaded, ok)
	}
}

func extractXMLInt(body, tag string) int {
	open := "<" + tag + ">"
	close := "</" + tag + ">"
	i := strings.Index(body, open)
	j := strings.Index(body, close)
	if i < 0 || j <= i {
		return 0
	}
	v, _ := strconv.Atoi(body[i+len(open) : j])
	return v
}

func TestLoadSyncedLookupReflectsActualLocalFiles(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	// Manually placed file in targetDir (not in sync-state.json).
	if err := os.WriteFile(filepath.Join(targetDir, "MANUAL.JPG"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	// File recorded in sync-state.json, but deleted from disk.
	store, err := syncengine.OpenStore(filepath.Join(root, "sync-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(syncengine.ItemRecord{
		Key:              "deleted-key",
		CameraID:         "cam-1",
		OriginalFileName: "DELETED.JPG",
		Size:             5,
		TargetPath:       filepath.Join(targetDir, "DELETED.JPG"),
		Status:           syncengine.StatusCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	lookup := loadSyncedLookup(configPath, "cam-1", targetDir)
	if !lookup[syncedKey("MANUAL.JPG", 5)] {
		t.Fatal("expected manually placed local file to be marked synced")
	}
	if lookup[syncedKey("DELETED.JPG", 5)] {
		t.Fatal("expected deleted file not to be marked synced")
	}
}
