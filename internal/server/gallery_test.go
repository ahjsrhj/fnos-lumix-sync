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
			case "getstate":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
				return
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

func TestGalleryVideoDoesNotEnterNASImageDecodePath(t *testing.T) {
	for _, protocol := range []string{
		"http-get:*:video/mp4:PANASONIC.COM_PN=CAM_AVC_MP4;OriginalFileName='CLIP.MP4'",
		"http-get:*:video/mp4:PANASONIC.COM_PN=CAM_FOCUS_SELECT_MP4;OriginalFileName='CLIP.MP4'",
	} {
		t.Run(protocol, func(t *testing.T) {
			const localPath = "/nas/CLIP.MP4"
			item := lumixsync.GalleryItem{
				ID:    "video-item",
				Class: "object.item.videoItem",
				Resources: []lumixsync.MediaResource{{
					Protocol: protocol,
					Size:     4096,
					URL:      "http://127.0.0.1/CLIP.MP4",
				}},
			}
			photo, cached := buildGalleryPhoto(item, nil, map[string]string{
				syncedKey("CLIP.MP4", 4096): localPath,
			})
			if photo.Kind != "video" || !photo.Synced {
				t.Fatalf("unexpected video metadata: %+v", photo)
			}
			if photo.HasThumb || photo.HasPreview {
				t.Fatalf("video was incorrectly exposed as a NAS image thumbnail: %+v", photo)
			}
			if cached.localJPGPath != "" || cached.localRAWPath != "" {
				t.Fatalf("video was passed to an image-only NAS decoder path: %+v", cached)
			}
			if len(cached.localPaths) != 1 || cached.localPaths[0] != localPath {
				t.Fatalf("video path was not retained for deletion/status: %+v", cached)
			}
		})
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
			case "getstate":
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
	if lookup[syncedKey("MANUAL.JPG", 5)] != filepath.Join(targetDir, "MANUAL.JPG") {
		t.Fatalf("expected manually placed local file path, got %q", lookup[syncedKey("MANUAL.JPG", 5)])
	}
	if lookup[syncedKey("DELETED.JPG", 5)] != "" {
		t.Fatalf("expected deleted file not to be marked synced, got %q", lookup[syncedKey("DELETED.JPG", 5)])
	}
}

func makeTestJPEGWithExifOrientation(t *testing.T, w, h, orientation int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	src := raw.Bytes()
	if orientation <= 1 {
		return src
	}
	// Inject minimal APP1 Exif segment with TIFF little-endian IFD0 Orientation tag right after SOI (FF D8).
	exif := []byte{
		'E', 'x', 'i', 'f', 0, 0,
		'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00,
		0x01, 0x00, // 1 entry
		0x12, 0x01, // tag 0x0112 (Orientation)
		0x03, 0x00, // type SHORT
		0x01, 0x00, 0x00, 0x00, // count 1
		byte(orientation), 0x00, 0x00, 0x00, // value
		0x00, 0x00, 0x00, 0x00, // next IFD
	}
	segLen := len(exif) + 2
	var out bytes.Buffer
	out.Write(src[:2])
	out.Write([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen & 0xFF)})
	out.Write(exif)
	out.Write(src[2:])
	return out.Bytes()
}

func makeSyntheticRW2(jpegBytes []byte) []byte {
	// Little-endian Panasonic RW2 header ("II", magic 0x0055, IFD0 at offset 8)
	// with 1 entry: tag 0x002E (JpgFromRaw) pointing right after the IFD.
	const jpgOffset = 8 + 2 + 12 + 4 // 26
	out := make([]byte, jpgOffset+len(jpegBytes))
	out[0], out[1] = 'I', 'I'
	out[2], out[3] = 0x55, 0x00
	out[4] = 8 // IFD0 offset
	out[8] = 1 // 1 entry
	// Entry at offset 10: tag=0x002E, type=7 (UNDEFINED), count=len(jpegBytes), offset=jpgOffset
	out[10], out[11] = 0x2E, 0x00
	out[12], out[13] = 0x07, 0x00
	n := uint32(len(jpegBytes))
	out[14], out[15], out[16], out[17] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
	out[18] = jpgOffset
	copy(out[jpgOffset:], jpegBytes)
	return out
}

func TestGallerySyncedReadsThumbAndPreviewFromNAS(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	nasJPEG := makeTestJPEGWithExifOrientation(t, 1200, 800, 6)
	nasPath := filepath.Join(targetDir, "P1000100.JPG")
	if err := os.WriteFile(nasPath, nasJPEG, 0o600); err != nil {
		t.Fatal(err)
	}
	rawPreview := makeTestJPEGWithExifOrientation(t, 320, 200, 1)
	nasRW2 := makeSyntheticRW2(rawPreview)
	if err := os.WriteFile(filepath.Join(targetDir, "P1000101.RW2"), nasRW2, 0o600); err != nil {
		t.Fatal(err)
	}

	var baseURL string
	cameraMediaHits := 0
	cameraServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/cam.cgi":
			q := request.URL.Query()
			switch q.Get("mode") {
			case "camcmd":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			case "getstate":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			case "get_content_info":
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>2</total_content_number><current_position>0</current_position></camrply>")
			}
		case "/Server0/CDS_control":
			didl := fmt.Sprintf(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/"><item id="item-jpg"><dc:title>P1000100</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/cam-thumb-1.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_LRGTN">%s/cam-preview-1.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P1000100.JPG'" size="%d">%s/org1.jpg</res></item><item id="item-raw"><dc:title>P1000101</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/cam-thumb-2.jpg</res><res protocolInfo="http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='P1000101.RW2'" size="%d">%s/org2.rw2</res></item></DIDL-Lite>`,
				baseURL, baseURL, len(nasJPEG), baseURL, baseURL, len(nasRW2), baseURL)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>2</NumberReturned><TotalMatches>2</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
		default:
			cameraMediaHits++
			http.Error(response, "camera media should not be requested for synced photos", http.StatusInternalServerError)
		}
	}))
	defer cameraServer.Close()
	baseURL = cameraServer.URL

	host, portText, _ := net.SplitHostPort(cameraServer.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	runtime, err := NewRuntime("test", filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	runtime.config.TargetDirectory = targetDir
	runtime.camera = &cameraSession{
		device: lumixsync.Device{Address: host, ControlPort: port, DLNAPort: port, UDN: "cam-nas"},
		token:  "sess",
	}
	handler := HandlerWithRuntime("test", runtime)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=0&limit=24&order=asc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("gallery status %d: %s", rec.Code, rec.Body.String())
	}
	var payload GalleryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 2 || !payload.Items[0].Synced || !payload.Items[1].Synced {
		t.Fatalf("expected both items synced, got %+v", payload.Items)
	}

	// Synced JPG thumbnail: read from NAS, downscaled <= 512, rotated by EXIF orientation=6 -> portrait (341x512).
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-jpg&size=thumb", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Lumix-Source") != "nas" {
		t.Fatalf("expected NAS thumb, got status=%d source=%q", rec.Code, rec.Header().Get("X-Lumix-Source"))
	}
	thumbImg, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode NAS thumb: %v", err)
	}
	if thumbImg.Bounds().Dx() >= thumbImg.Bounds().Dy() || thumbImg.Bounds().Dy() != nasThumbMaxDimension {
		t.Fatalf("expected oriented portrait thumb height=%d, got %dx%d", nasThumbMaxDimension, thumbImg.Bounds().Dx(), thumbImg.Bounds().Dy())
	}

	// Synced JPG preview: read exact full file from NAS.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-jpg&size=preview", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Lumix-Source") != "nas" || !bytes.Equal(rec.Body.Bytes(), nasJPEG) {
		t.Fatalf("expected exact NAS preview JPEG, got status=%d source=%q len=%d", rec.Code, rec.Header().Get("X-Lumix-Source"), rec.Body.Len())
	}

	// Synced RAW-only photo: extracts embedded JPEG from RW2 on NAS.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-raw&size=preview", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Lumix-Source") != "nas" || !bytes.Equal(rec.Body.Bytes(), rawPreview) {
		t.Fatalf("expected NAS RW2 preview, got status=%d source=%q len=%d", rec.Code, rec.Header().Get("X-Lumix-Source"), rec.Body.Len())
	}

	if cameraMediaHits != 0 {
		t.Fatalf("expected 0 camera media requests for synced photos, got %d", cameraMediaHits)
	}
}

func TestGalleryDeleteNASCameraAndBoth(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	targetDir := filepath.Join(root, "photos")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}
	jpg1 := makeTestJPEGWithExifOrientation(t, 64, 48, 1)
	raw1 := []byte("RAW-DATA-ITEM-1")
	jpg3 := makeTestJPEGWithExifOrientation(t, 64, 48, 1)
	if err := os.WriteFile(filepath.Join(targetDir, "P1.JPG"), jpg1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "P1.RW2"), raw1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "P3.JPG"), jpg3, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := syncengine.OpenStore(filepath.Join(root, "sync-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []syncengine.ItemRecord{
		{Key: "k-p1-jpg", CameraID: "cam-del", OriginalFileName: "P1.JPG", Size: int64(len(jpg1)), TargetPath: filepath.Join(targetDir, "P1.JPG"), Status: syncengine.StatusCompleted},
		{Key: "k-p1-raw", CameraID: "cam-del", OriginalFileName: "P1.RW2", Size: int64(len(raw1)), TargetPath: filepath.Join(targetDir, "P1.RW2"), Status: syncengine.StatusCompleted},
		{Key: "k-p3-jpg", CameraID: "cam-del", OriginalFileName: "P3.JPG", Size: int64(len(jpg3)), TargetPath: filepath.Join(targetDir, "P3.JPG"), Status: syncengine.StatusCompleted},
	} {
		if err := store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	var baseURL string
	destroyed := make(map[string]int)
	restrictedID := "item-locked"
	cameraServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/cam.cgi":
			q := request.URL.Query()
			switch q.Get("mode") {
			case "camcmd":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			case "getstate":
				fmt.Fprint(response, "<camrply><result>ok</result></camrply>")
			case "get_content_info":
				fmt.Fprint(response, "<camrply><result>ok</result><total_content_number>4</total_content_number><current_position>0</current_position></camrply>")
			}
		case "/Server0/CDS_control":
			bodyBytes, _ := io.ReadAll(request.Body)
			body := string(bodyBytes)
			if strings.Contains(request.Header.Get("SOAPAction"), "DestroyObject") {
				open := "<ObjectID>"
				closeTag := "</ObjectID>"
				i := strings.Index(body, open)
				j := strings.Index(body, closeTag)
				objID := ""
				if i >= 0 && j > i {
					objID = body[i+len(open) : j]
				}
				if objID == restrictedID {
					response.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(response, `<s:Envelope><s:Body><s:Fault><detail><UPnPError><errorCode>711</errorCode><errorDescription>Restricted object</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`)
					return
				}
				destroyed[objID]++
				fmt.Fprint(response, `<s:Envelope><s:Body><u:DestroyObjectResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"/></s:Body></s:Envelope>`)
				return
			}
			didl := fmt.Sprintf(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/">`+
				`<item id="item-1"><dc:title>P1</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/cam-t1.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P1.JPG'" size="%d">%s/p1.jpg</res><res protocolInfo="http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='P1.RW2'" size="%d">%s/p1.rw2</res></item>`+
				`<item id="item-2"><dc:title>P2</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/cam-t2.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P2.JPG'" size="999">%s/p2.jpg</res></item>`+
				`<item id="item-3"><dc:title>P3</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN">%s/cam-t3.jpg</res><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P3.JPG'" size="%d">%s/p3.jpg</res></item>`+
				`<item id="item-locked"><dc:title>LOCKED</dc:title><res protocolInfo="http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='LOCKED.JPG'" size="555">%s/locked.jpg</res></item>`+
				`</DIDL-Lite>`,
				baseURL, len(jpg1), baseURL, len(raw1), baseURL,
				baseURL, baseURL,
				baseURL, len(jpg3), baseURL,
				baseURL)
			var escaped strings.Builder
			_ = xml.EscapeText(&escaped, []byte(didl))
			fmt.Fprintf(response, `<Envelope><Body><BrowseResponse><Result>%s</Result><NumberReturned>4</NumberReturned><TotalMatches>4</TotalMatches></BrowseResponse></Body></Envelope>`, escaped.String())
		case "/cam-t1.jpg":
			response.Header().Set("Content-Type", "image/jpeg")
			fmt.Fprint(response, "CAM-FALLBACK-THUMB")
		default:
			http.NotFound(response, request)
		}
	}))
	defer cameraServer.Close()
	baseURL = cameraServer.URL

	host, portText, _ := net.SplitHostPort(cameraServer.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	runtime, err := NewRuntime("test", configPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime.config.TargetDirectory = targetDir
	runtime.camera = &cameraSession{
		device: lumixsync.Device{Address: host, ControlPort: port, DLNAPort: port, UDN: "cam-del"},
		token:  "sess",
	}
	handler := HandlerWithRuntime("test", runtime)

	// Browse first to populate gallery cache.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery?start=0&limit=24&order=asc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("browse failed: %d %s", rec.Code, rec.Body.String())
	}

	// CSRF protection: missing X-Requested-With -> 403.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gallery/delete", bytes.NewBufferString(`{"itemIds":["item-1"],"target":"nas"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", rec.Code)
	}

	postDelete := func(body string) (int, GalleryDeleteResponse) {
		req := httptest.NewRequest(http.MethodPost, "/api/gallery/delete", bytes.NewBufferString(body))
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out GalleryDeleteResponse
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode delete response: %v", err)
			}
		}
		return rec.Code, out
	}

	// 1. Delete NAS only on [item-1 (synced JPG+RAW), item-2 (unsynced)].
	code, res := postDelete(`{"itemIds":["item-1","item-2"],"target":"nas"}`)
	if code != http.StatusOK || res.NASDeleted != 1 || res.NASFiles != 2 || res.Skipped != 1 || res.CameraDeleted != 0 || res.Failed != 0 {
		t.Fatalf("unexpected NAS delete result: code=%d %+v", code, res)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "P1.JPG")); !os.IsNotExist(err) {
		t.Fatal("expected P1.JPG removed from NAS")
	}
	if _, err := os.Stat(filepath.Join(targetDir, "P1.RW2")); !os.IsNotExist(err) {
		t.Fatal("expected P1.RW2 removed from NAS")
	}
	if destroyed["item-1"] != 0 {
		t.Fatal("expected camera photo not deleted for target=nas")
	}
	reloadedStore, err := syncengine.OpenStore(filepath.Join(root, "sync-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloadedStore.Get("k-p1-jpg"); ok {
		t.Fatal("expected k-p1-jpg removed from sync-state.json")
	}
	if _, ok := reloadedStore.Get("k-p1-raw"); ok {
		t.Fatal("expected k-p1-raw removed from sync-state.json")
	}
	// After deleting NAS file, thumb request for item-1 should fall back to camera!
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gallery/thumb?id=item-1&size=thumb", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Lumix-Source") != "camera" || rec.Body.String() != "CAM-FALLBACK-THUMB" {
		t.Fatalf("expected camera fallback after NAS delete, got %d src=%q body=%q", rec.Code, rec.Header().Get("X-Lumix-Source"), rec.Body.String())
	}

	// 2. Delete camera only on item-2.
	code, res = postDelete(`{"itemIds":["item-2"],"target":"camera"}`)
	if code != http.StatusOK || res.CameraDeleted != 1 || res.NASDeleted != 0 || res.Failed != 0 || destroyed["item-2"] != 1 {
		t.Fatalf("unexpected camera delete result: code=%d %+v destroyed=%v", code, res, destroyed)
	}

	// 3. Delete both camera and NAS on item-3.
	code, res = postDelete(`{"itemIds":["item-3"],"target":"both"}`)
	if code != http.StatusOK || res.CameraDeleted != 1 || res.NASDeleted != 1 || res.Failed != 0 || destroyed["item-3"] != 1 {
		t.Fatalf("unexpected both delete result: code=%d %+v destroyed=%v", code, res, destroyed)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "P3.JPG")); !os.IsNotExist(err) {
		t.Fatal("expected P3.JPG removed from NAS")
	}

	// 4. Restricted camera object reports friendly error.
	code, res = postDelete(`{"itemIds":["item-locked"],"target":"camera"}`)
	if code != http.StatusOK || res.Failed != 1 || res.CameraDeleted != 0 || !strings.Contains(res.Message, "写保护") {
		t.Fatalf("expected friendly restricted error, got code=%d %+v", code, res)
	}
}
