package syncsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

type Source struct {
	Gallery    *lumixsync.GalleryClient
	Media      *lumixsync.MediaClient
	ObjectID   string
	IncludeRAW bool
	MaxEntries int
	mu         sync.RWMutex
	urls       map[string]string
}

func (source *Source) ListMedia(ctx context.Context, pageSize int) ([]syncengine.MediaItem, error) {
	if source.Gallery == nil || source.Media == nil || source.ObjectID == "" {
		return nil, errors.New("camera gallery source is not configured")
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	maxEntries := source.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 100000
	}
	type folder struct {
		id    string
		depth int
	}
	pending := []folder{{id: source.ObjectID}}
	seen := map[string]bool{source.ObjectID: true}
	entries := make([]lumixsync.GalleryItem, 0)
	scanned := 0
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		if current.depth > 32 || scanned >= maxEntries {
			return nil, errors.New("gallery traversal limit exceeded")
		}
		page, err := source.Gallery.ListChildren(ctx, current.id, pageSize, maxEntries-scanned)
		if err != nil {
			return nil, err
		}
		scanned += page.NumberReturned
		for _, container := range page.Containers {
			if seen[container.ID] {
				return nil, errors.New("duplicate or cyclic gallery object")
			}
			seen[container.ID] = true
			pending = append(pending, folder{id: container.ID, depth: current.depth + 1})
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				return nil, errors.New("duplicate or cyclic gallery object")
			}
			seen[item.ID] = true
			entries = append(entries, item)
		}
	}
	items := make([]syncengine.MediaItem, 0)
	urls := make(map[string]string)
	for _, entry := range entries {
		recognized := false
		for _, resource := range entry.Resources {
			kind := ""
			switch {
			case strings.Contains(resource.Protocol, "CAM_RAW_JPG"), strings.Contains(resource.Protocol, "CAM_HSP_RAW_JPG"):
				return nil, errors.New("combined RAW/JPEG resource requires protocol verification")
			case strings.Contains(resource.Protocol, "CAM_HSP_RAW"), strings.Contains(resource.Protocol, "CAM_RAW"):
				recognized = true
				if source.IncludeRAW {
					kind = "raw"
				}
			case strings.Contains(resource.Protocol, "CAM_HSP_JPG"), strings.Contains(resource.Protocol, "CAM_ORG"):
				recognized = true
				kind = "image"
			case strings.Contains(resource.Protocol, "CAM_AVC_MP4_ORG"), strings.Contains(resource.Protocol, "CAM_AVC_MP4_4K_ORG"):
				recognized = true
			}
			if kind == "" {
				continue
			}
			name := originalName(resource.Protocol)
			if name == "" || resource.Size <= 0 || strings.TrimSpace(resource.URL) == "" {
				return nil, errors.New("camera resource lacks verified name, size, or URL")
			}
			if err := source.Media.ValidateURL(strings.TrimSpace(resource.URL)); err != nil {
				return nil, err
			}
			digest := sha256.Sum256([]byte(entry.ID + "\x00" + kind + "\x00" + name))
			id := hex.EncodeToString(digest[:])
			if _, exists := urls[id]; exists {
				return nil, errors.New("duplicate media identity")
			}
			urls[id] = strings.TrimSpace(resource.URL)
			items = append(items, syncengine.MediaItem{ImageID: id, OriginalFileName: name, DateWithMS: entry.Date, Size: resource.Size})
		}
		if !recognized {
			return nil, errors.New("gallery item has no recognized original resource")
		}
	}
	source.mu.Lock()
	source.urls = urls
	source.mu.Unlock()
	return items, nil
}

func (source *Source) OpenMedia(ctx context.Context, item syncengine.MediaItem) (io.ReadCloser, error) {
	source.mu.RLock()
	url, ok := source.urls[item.ImageID]
	source.mu.RUnlock()
	if !ok {
		return nil, errors.New("media is not in the current gallery")
	}
	response, err := source.Media.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	if response.ContentLength >= 0 && response.ContentLength != item.Size {
		response.Body.Close()
		return nil, errors.New("camera media length does not match gallery")
	}
	return response.Body, nil
}

func originalName(protocol string) string {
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
