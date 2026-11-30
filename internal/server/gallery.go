package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

type cachedMediaURLs struct {
	thumbURL   string
	previewURL string
	item       lumixsync.GalleryItem
}

type cachedThumb struct {
	data        []byte
	contentType string
}

const maxThumbCacheBytes = 32 << 20

type GalleryFolder struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type GalleryPhoto struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Date       string   `json:"date,omitempty"`
	Kind       string   `json:"kind"`
	Formats    []string `json:"formats"`
	Size       int64    `json:"size"`
	RawSize    int64    `json:"rawSize,omitempty"`
	HasThumb   bool     `json:"hasThumb"`
	HasPreview bool     `json:"hasPreview"`
	Synced     bool     `json:"synced"`
}

type GalleryResponse struct {
	ObjectID   string          `json:"objectId"`
	Order      string          `json:"order"`
	Start      int             `json:"start"`
	Limit      int             `json:"limit"`
	Returned   int             `json:"returned"`
	Total      int             `json:"total"`
	Containers []GalleryFolder `json:"containers"`
	Items      []GalleryPhoto  `json:"items"`
	Camera     string          `json:"camera,omitempty"`
}

var (
	errGalleryNotPaired = errors.New("请先在「相机连接」页完成配对。")
	errGalleryBusy      = errors.New("当前正在同步，请等待同步完成后再浏览照片。")
	errThumbNotFound    = errors.New("缩略图不可用。")
)

func (runtime *Runtime) BrowseGallery(ctx context.Context, objectID string, start, limit int, order string, forceRefresh bool) (GalleryResponse, error) {
	if objectID == "" {
		objectID = "0"
	}
	if start < 0 {
		start = 0
	}
	if limit <= 0 {
		limit = 24
	}
	if limit > 100 {
		limit = 100
	}
	if order != "asc" {
		order = "desc"
	}

	runtime.mu.RLock()
	if runtime.camera == nil || (!runtime.camera.sessionless && runtime.camera.token == "") || runtime.camera.device.UDN == "" {
		runtime.mu.RUnlock()
		return GalleryResponse{}, errGalleryNotPaired
	}
	if runtime.task.State == "running" {
		runtime.mu.RUnlock()
		return GalleryResponse{}, errGalleryBusy
	}
	camera := *runtime.camera
	run := runtime.pairRun
	config := runtime.config
	configPath := runtime.configPath
	cameraDisplay := runtime.pairing.Camera
	runtime.mu.RUnlock()

	ip, err := resolveCameraIP(ctx, camera.device.Host())
	if err != nil {
		return GalleryResponse{}, errors.New("相机地址不可达。")
	}

	cameraClient, err := lumixsync.NewClient(camera.device.ControlOrigin(), nil)
	if err != nil {
		return GalleryResponse{}, errors.New("相机控制地址无效。")
	}

	runtime.galleryMu.Lock()
	needPlayback := forceRefresh || runtime.playbackReadyRun != run
	runtime.galleryMu.Unlock()

	if needPlayback {
		if err := cameraClient.EnsurePlaybackReady(ctx, camera.token); err != nil {
			log.Printf("gallery playback switch failed: %s", sanitizeLogError(err, camera.token))
			return GalleryResponse{}, errors.New("无法切换相机到回放模式，请确认相机在线且未在拍摄。")
		}
		runtime.galleryMu.Lock()
		runtime.playbackReadyRun = run
		runtime.galleryMu.Unlock()
	}

	galleryClient, err := lumixsync.NewGalleryClientWithPath(camera.device.DLNAOrigin(), camera.device.ContentDirectory, nil)
	if err != nil {
		return GalleryResponse{}, errors.New("相机图库地址无效。")
	}
	mediaClient, err := lumixsync.NewMediaClient(ip.String(), camera.token, nil)
	if err != nil {
		return GalleryResponse{}, errors.New("相机媒体客户端初始化失败。")
	}

	browseWithRetry := func(rawStart, rawCount int) (lumixsync.GalleryPage, error) {
		page, err := galleryClient.Browse(ctx, objectID, rawStart, rawCount)
		if err != nil {
			var upnpErr *lumixsync.UPnPError
			if errors.As(err, &upnpErr) && upnpErr.Code == 701 && !needPlayback {
				// Camera may have left playback mode; re-enter playback once and retry.
				if prepErr := cameraClient.EnsurePlaybackReady(ctx, camera.token); prepErr == nil {
					needPlayback = true
					runtime.galleryMu.Lock()
					runtime.playbackReadyRun = run
					runtime.galleryMu.Unlock()
					page, err = galleryClient.Browse(ctx, objectID, rawStart, rawCount)
				}
			}
		}
		return page, err
	}

	var page lumixsync.GalleryPage
	if order == "desc" {
		probe, err := browseWithRetry(0, 1)
		if err != nil {
			log.Printf("gallery browse failed (object=%s start=%d order=%s): %s", objectID, start, order, sanitizeLogError(err, camera.token))
			return GalleryResponse{}, errors.New("读取相机图库失败，请确认相机在线并重试。")
		}
		if probe.TotalMatches == 0 {
			page = probe
		} else if len(probe.Containers) > 0 && len(probe.Items) == 0 {
			page, err = browseWithRetry(start, limit)
			if err != nil {
				log.Printf("gallery browse failed (object=%s start=%d order=%s): %s", objectID, start, order, sanitizeLogError(err, camera.token))
				return GalleryResponse{}, errors.New("读取相机图库失败，请确认相机在线并重试。")
			}
		} else {
			total := probe.TotalMatches
			endExclusive := total - start
			if endExclusive <= 0 {
				page = lumixsync.GalleryPage{TotalMatches: total}
			} else {
				rawStart := endExclusive - limit
				if rawStart < 0 {
					rawStart = 0
				}
				rawCount := endExclusive - rawStart
				if rawStart == 0 && rawCount == 1 && probe.NumberReturned == 1 {
					page = probe
				} else {
					page, err = browseWithRetry(rawStart, rawCount)
					if err != nil {
						log.Printf("gallery browse failed (object=%s start=%d order=%s): %s", objectID, start, order, sanitizeLogError(err, camera.token))
						return GalleryResponse{}, errors.New("读取相机图库失败，请确认相机在线并重试。")
					}
				}
				for i, j := 0, len(page.Items)-1; i < j; i, j = i+1, j-1 {
					page.Items[i], page.Items[j] = page.Items[j], page.Items[i]
				}
			}
		}
	} else {
		var err error
		page, err = browseWithRetry(start, limit)
		if err != nil {
			log.Printf("gallery browse failed (object=%s start=%d order=%s): %s", objectID, start, order, sanitizeLogError(err, camera.token))
			return GalleryResponse{}, errors.New("读取相机图库失败，请确认相机在线并重试。")
		}
	}

	syncedLookup := loadSyncedLookup(configPath, camera.device.UDN, config.TargetDirectory)

	containers := make([]GalleryFolder, 0, len(page.Containers))
	for _, c := range page.Containers {
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = c.ID
		}
		containers = append(containers, GalleryFolder{ID: c.ID, Title: title})
	}

	items := make([]GalleryPhoto, 0, len(page.Items))
	cached := make(map[string]cachedMediaURLs, len(page.Items))
	for _, item := range page.Items {
		photo, urls := buildGalleryPhoto(item, mediaClient, syncedLookup)
		urls.item = item
		items = append(items, photo)
		cached[item.ID] = urls
	}

	runtime.galleryMu.Lock()
	if runtime.galleryRun != run || runtime.galleryThumbs == nil {
		runtime.galleryThumbs = make(map[string]cachedMediaURLs)
		runtime.thumbCache = make(map[string]cachedThumb)
		runtime.thumbCacheBytes = 0
		runtime.galleryRun = run
	}
	// Cap cache size to avoid unbounded memory growth on huge SD cards.
	if len(runtime.galleryThumbs) > 4000 {
		runtime.galleryThumbs = make(map[string]cachedMediaURLs, len(cached))
	}
	for id, urls := range cached {
		runtime.galleryThumbs[id] = urls
	}
	runtime.galleryMu.Unlock()

	if cameraDisplay == "" {
		cameraDisplay = camera.device.Name
	}
	return GalleryResponse{
		ObjectID:   objectID,
		Order:      order,
		Start:      start,
		Limit:      limit,
		Returned:   page.NumberReturned,
		Total:      page.TotalMatches,
		Containers: containers,
		Items:      items,
		Camera:     cameraDisplay,
	}, nil
}

func (runtime *Runtime) FetchGalleryThumb(ctx context.Context, itemID, size string) ([]byte, string, error) {
	if strings.TrimSpace(itemID) == "" {
		return nil, "", errThumbNotFound
	}
	if size != "preview" {
		size = "thumb"
	}
	runtime.mu.RLock()
	if runtime.camera == nil || (!runtime.camera.sessionless && runtime.camera.token == "") {
		runtime.mu.RUnlock()
		return nil, "", errGalleryNotPaired
	}
	camera := *runtime.camera
	run := runtime.pairRun
	runtime.mu.RUnlock()

	cacheKey := itemID + ":" + size
	runtime.galleryMu.Lock()
	if runtime.galleryRun == run && runtime.thumbCache != nil {
		if hit, ok := runtime.thumbCache[cacheKey]; ok {
			runtime.galleryMu.Unlock()
			return hit.data, hit.contentType, nil
		}
	}
	var urls cachedMediaURLs
	var ok bool
	if runtime.galleryRun == run && runtime.galleryThumbs != nil {
		urls, ok = runtime.galleryThumbs[itemID]
	}
	runtime.galleryMu.Unlock()
	if !ok {
		return nil, "", errThumbNotFound
	}

	targetURL := urls.thumbURL
	if size == "preview" {
		if urls.previewURL != "" {
			targetURL = urls.previewURL
		}
	} else if targetURL == "" {
		targetURL = urls.previewURL
	}
	if targetURL == "" {
		return nil, "", errThumbNotFound
	}

	ip, err := resolveCameraIP(ctx, camera.device.Host())
	if err != nil {
		return nil, "", errThumbNotFound
	}
	mediaClient, err := lumixsync.NewMediaClient(ip.String(), camera.token, runtime.thumbClient)
	if err != nil {
		return nil, "", errThumbNotFound
	}

	sem := runtime.thumbSem
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
		defer func() { <-sem }()
	}

	// Re-check cache after acquiring semaphore in case another request just populated it.
	runtime.galleryMu.Lock()
	if runtime.galleryRun == run && runtime.thumbCache != nil {
		if hit, ok := runtime.thumbCache[cacheKey]; ok {
			runtime.galleryMu.Unlock()
			return hit.data, hit.contentType, nil
		}
	}
	runtime.galleryMu.Unlock()

	started := time.Now()
	response, err := mediaClient.Open(ctx, targetURL)
	if err != nil {
		log.Printf("gallery thumb fetch failed (id=%s size=%s elapsed=%s): %s", itemID, size, time.Since(started).Round(time.Millisecond), sanitizeLogError(err, camera.token))
		return nil, "", err
	}
	const maxThumbBytes = 24 << 20
	data, readErr := io.ReadAll(io.LimitReader(response.Body, maxThumbBytes+1))
	_ = response.Body.Close()
	if readErr != nil || len(data) > maxThumbBytes {
		log.Printf("gallery thumb read failed (id=%s size=%s elapsed=%s): %v", itemID, size, time.Since(started).Round(time.Millisecond), readErr)
		return nil, "", errors.New("thumbnail read failed")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		log.Printf("gallery thumb slow (id=%s size=%s bytes=%d elapsed=%s)", itemID, size, len(data), elapsed.Round(time.Millisecond))
	}

	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "image/jpeg"
	}
	if rotateHeader := strings.TrimSpace(response.Header.Get("X-ROTATE_INFO")); rotateHeader != "" {
		if orientation, parseErr := strconv.Atoi(rotateHeader); parseErr == nil && orientation >= 2 && orientation <= 8 {
			if rotated, ok := applyJPEGOrientation(data, orientation); ok {
				data = rotated
				contentType = "image/jpeg"
			}
		}
	}

	// Cache thumbnails & previews (up to 4 MiB per item) so repeated views never hit the camera.
	if len(data) > 0 && len(data) <= 4<<20 {
		runtime.galleryMu.Lock()
		if runtime.galleryRun == run {
			if runtime.thumbCache == nil || runtime.thumbCacheBytes+len(data) > maxThumbCacheBytes {
				runtime.thumbCache = make(map[string]cachedThumb)
				runtime.thumbCacheBytes = 0
			}
			runtime.thumbCache[cacheKey] = cachedThumb{data: data, contentType: contentType}
			runtime.thumbCacheBytes += len(data)
		}
		runtime.galleryMu.Unlock()
	}
	return data, contentType, nil
}

func buildGalleryPhoto(item lumixsync.GalleryItem, mediaClient *lumixsync.MediaClient, syncedLookup map[string]bool) (GalleryPhoto, cachedMediaURLs) {
	var thumbURL, previewURL, orgJpgURL string
	var jpgName, rawName, videoName string
	var jpgSize, rawSize, videoSize int64
	var hasJPG, hasRAW, hasVideo bool

	for _, res := range item.Resources {
		rawURL := strings.TrimSpace(res.URL)
		validURL := rawURL != "" && mediaClient != nil && mediaClient.ValidateURL(rawURL) == nil
		proto := res.Protocol
		name := extractOriginalFileName(proto)

		switch {
		case strings.Contains(proto, "CAM_TN"):
			if validURL && thumbURL == "" {
				thumbURL = rawURL
			}
		case strings.Contains(proto, "CAM_LRGTN"):
			if validURL && previewURL == "" {
				previewURL = rawURL
			}
		case strings.Contains(proto, "CAM_HSP_RAW_JPG"), strings.Contains(proto, "CAM_RAW_JPG"):
			hasJPG = true
			hasRAW = true
			if name != "" && jpgName == "" {
				jpgName = name
			}
			if res.Size > 0 && jpgSize == 0 {
				jpgSize = res.Size
			}
		case strings.Contains(proto, "CAM_HSP_RAW"), strings.Contains(proto, "CAM_RAW"):
			hasRAW = true
			if name != "" && rawName == "" {
				rawName = name
			}
			if res.Size > 0 {
				rawSize = res.Size
			}
		case strings.Contains(proto, "CAM_HSP_JPG"), strings.Contains(proto, "CAM_ORG"):
			hasJPG = true
			if name != "" && jpgName == "" {
				jpgName = name
			}
			if res.Size > 0 && jpgSize == 0 {
				jpgSize = res.Size
			}
			if validURL && orgJpgURL == "" {
				orgJpgURL = rawURL
			}
		case strings.Contains(proto, "CAM_AVC_MP4"), strings.Contains(proto, "CAM_AVC_MOV"), strings.Contains(proto, "CAM_AVC_TS"), strings.Contains(strings.ToLower(proto), "video/"):
			hasVideo = true
			if name != "" && videoName == "" {
				videoName = name
			}
			if res.Size > 0 && videoSize == 0 {
				videoSize = res.Size
			}
		default:
			if validURL && strings.Contains(strings.ToLower(proto), "image/jpeg") {
				if thumbURL == "" {
					thumbURL = rawURL
				}
				if previewURL == "" {
					previewURL = rawURL
				}
			}
		}
	}

	if previewURL == "" {
		if orgJpgURL != "" {
			previewURL = orgJpgURL
		} else {
			previewURL = thumbURL
		}
	}
	if thumbURL == "" {
		thumbURL = previewURL
	}

	title := jpgName
	if title == "" {
		title = rawName
	}
	if title == "" {
		title = videoName
	}
	if title == "" {
		title = strings.TrimSpace(item.Title)
	}
	if title == "" {
		title = item.ID
	}

	kind := "photo"
	if hasVideo && !hasJPG && !hasRAW {
		kind = "video"
	} else if !hasJPG && !hasRAW && !hasVideo {
		if strings.Contains(strings.ToLower(item.Class), "video") {
			kind = "video"
		} else if !strings.Contains(strings.ToLower(item.Class), "image") {
			kind = "other"
		}
	}

	formats := make([]string, 0, 2)
	if hasJPG {
		formats = append(formats, "JPG")
	}
	if hasRAW {
		formats = append(formats, "RAW")
	}
	if hasVideo {
		formats = append(formats, "VIDEO")
	}
	if len(formats) == 0 {
		formats = append(formats, "MEDIA")
	}

	size := jpgSize
	if size == 0 {
		size = rawSize
	}
	if size == 0 {
		size = videoSize
	}

	synced := false
	if syncedLookup != nil {
		if jpgName != "" && jpgSize > 0 && syncedLookup[syncedKey(jpgName, jpgSize)] {
			synced = true
		} else if rawName != "" && rawSize > 0 && syncedLookup[syncedKey(rawName, rawSize)] {
			synced = true
		}
	}

	return GalleryPhoto{
		ID:         item.ID,
		Title:      title,
		Date:       strings.TrimSpace(item.Date),
		Kind:       kind,
		Formats:    formats,
		Size:       size,
		RawSize:    rawSize,
		HasThumb:   thumbURL != "",
		HasPreview: previewURL != "",
		Synced:     synced,
	}, cachedMediaURLs{thumbURL: thumbURL, previewURL: previewURL}
}

func extractOriginalFileName(protocol string) string {
	const prefix = "OriginalFileName='"
	start := strings.Index(protocol, prefix)
	if start < 0 {
		return ""
	}
	value := protocol[start+len(prefix):]
	end := strings.IndexByte(value, '\'')
	if end < 0 {
		return ""
	}
	return value[:end]
}

func syncedKey(name string, size int64) string {
	return name + "\x00" + strconv.FormatInt(size, 10)
}

func loadSyncedLookup(configPath, cameraUDN, targetDir string) map[string]bool {
	if targetDir == "" {
		return nil
	}
	cleanTarget := filepath.Clean(targetDir)
	lookup := make(map[string]bool)
	if entries, err := os.ReadDir(cleanTarget); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			info, statErr := os.Lstat(filepath.Join(cleanTarget, name))
			if statErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
				continue
			}
			lookup[syncedKey(name, info.Size())] = true
		}
	}
	if configPath == "" || cameraUDN == "" {
		return lookup
	}
	statePath := filepath.Join(filepath.Dir(configPath), "sync-state.json")
	store, err := syncengine.OpenStore(statePath)
	if err != nil {
		return lookup
	}
	for _, record := range store.List() {
		if record.CameraID != cameraUDN || record.Status != syncengine.StatusCompleted {
			continue
		}
		if record.TargetPath == "" || record.OriginalFileName == "" || record.Size <= 0 {
			continue
		}
		cleanPath := filepath.Clean(record.TargetPath)
		rel, relErr := filepath.Rel(cleanTarget, cleanPath)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info, statErr := os.Lstat(cleanPath)
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != record.Size {
			continue
		}
		lookup[syncedKey(record.OriginalFileName, record.Size)] = true
	}
	return lookup
}

func (runtime *Runtime) lookupCachedGalleryItems(run uint64, selected map[string]bool) ([]lumixsync.GalleryItem, bool) {
	if len(selected) == 0 {
		return nil, false
	}
	runtime.galleryMu.Lock()
	defer runtime.galleryMu.Unlock()
	if runtime.galleryRun != run || runtime.galleryThumbs == nil {
		return nil, false
	}
	result := make([]lumixsync.GalleryItem, 0, len(selected))
	for id := range selected {
		entry, ok := runtime.galleryThumbs[id]
		if !ok || entry.item.ID == "" {
			return nil, false
		}
		result = append(result, entry.item)
	}
	return result, true
}

func resolveCameraIP(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("invalid camera IP")
	}
	return ips[0], nil
}

func handleGallery(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(response, http.MethodGet, http.MethodHead)
		return
	}
	query := request.URL.Query()
	objectID := strings.TrimSpace(query.Get("objectId"))
	if objectID == "" {
		objectID = "0"
	}
	start, _ := strconv.Atoi(query.Get("start"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 {
		limit = 24
	}
	order := strings.ToLower(strings.TrimSpace(query.Get("order")))
	if order != "asc" {
		order = "desc"
	}
	refresh := query.Get("refresh") == "1" || strings.EqualFold(query.Get("refresh"), "true")

	result, err := runtime.BrowseGallery(request.Context(), objectID, start, limit, order, refresh)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errGalleryNotPaired) || errors.Is(err, errGalleryBusy) {
			status = http.StatusConflict
		}
		http.Error(response, err.Error(), status)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func handleGalleryThumb(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(response, http.MethodGet, http.MethodHead)
		return
	}
	query := request.URL.Query()
	itemID := strings.TrimSpace(query.Get("id"))
	size := strings.TrimSpace(query.Get("size"))
	if size != "preview" {
		size = "thumb"
	}

	data, contentType, err := runtime.FetchGalleryThumb(request.Context(), itemID, size)
	if err != nil {
		switch {
		case errors.Is(err, errGalleryNotPaired):
			http.Error(response, err.Error(), http.StatusConflict)
		case errors.Is(err, errThumbNotFound):
			http.Error(response, err.Error(), http.StatusNotFound)
		default:
			http.Error(response, "无法读取缩略图。", http.StatusBadGateway)
		}
		return
	}

	response.Header().Set("Content-Type", contentType)
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Cache-Control", "private, max-age=600")
	response.Header().Set("Content-Length", strconv.Itoa(len(data)))
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(data)
	}
}

// applyJPEGOrientation applies Panasonic's X-ROTATE_INFO (standard EXIF orientation 2..8,
// matching LUMIX Sync A5/a.java e(Bitmap, byte)) directly to JPEG pixels.
func applyJPEGOrientation(raw []byte, orientation int) ([]byte, bool) {
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, false
	}
	var dst *image.RGBA
	switch orientation {
	case 2: // flip horizontal
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, y, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 3: // rotate 180
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 4: // flip vertical
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(x, h-1-y, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 5: // transpose (flip horizontal + rotate 270 CW)
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, x, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 6: // rotate 90 CW
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 7: // transverse (flip horizontal + rotate 90 CW)
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, w-1-x, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	case 8: // rotate 270 CW (90 CCW)
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(bounds.Min.X+x, bounds.Min.Y+y))
			}
		}
	default:
		return nil, false
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 90}); err != nil {
		return nil, false
	}
	return out.Bytes(), true
}

func sanitizeLogError(err error, secret string) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "[redacted]")
	}
	if idx := strings.Index(msg, "http://"); idx >= 0 {
		msg = fmt.Sprintf("%s[redacted-url]", msg[:idx])
	}
	if idx := strings.Index(msg, "https://"); idx >= 0 {
		msg = fmt.Sprintf("%s[redacted-url]", msg[:idx])
	}
	return msg
}
