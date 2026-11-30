package syncsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"

	"fnos-lumix-sync/internal/lumixsync"
	"fnos-lumix-sync/internal/syncengine"
)

type Source struct {
	Gallery        *lumixsync.GalleryClient
	Media          *lumixsync.MediaClient
	ObjectID       string
	IncludeRAW     bool
	MaxEntries     int
	SelectedIDs    map[string]bool
	PreloadedItems []lumixsync.GalleryItem
	mu             sync.RWMutex
	urls           map[string]string
}

func (source *Source) ListMedia(ctx context.Context, pageSize int) ([]syncengine.MediaItem, error) {
	if source.Media == nil || (len(source.PreloadedItems) == 0 && (source.Gallery == nil || source.ObjectID == "")) {
		return nil, errors.New("camera gallery source is not configured")
	}
	if pageSize <= 0 {
		pageSize = 24
	}
	entries := make([]lumixsync.GalleryItem, 0, len(source.PreloadedItems))
	if len(source.PreloadedItems) > 0 {
		entries = append(entries, source.PreloadedItems...)
	} else {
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
	}
	items := make([]syncengine.MediaItem, 0)
	urls := make(map[string]string)
	for _, entry := range entries {
		entryItems, entryURLs, err := source.extractEntryItems(entry, urls)
		if err != nil {
			return nil, err
		}
		for id, url := range entryURLs {
			urls[id] = url
		}
		items = append(items, entryItems...)
	}
	source.mu.Lock()
	source.urls = urls
	source.mu.Unlock()
	return items, nil
}

// ListMediaAfter traverses the camera gallery from newest to oldest and stops
// as soon as it locates the newest item already present locally (where isLocal
// returns true). It returns only the items after that anchor in ascending
// chronological order (plus any missing sibling resource of the anchor entry,
// e.g. a missing RAW when only its JPEG is local).
func (source *Source) ListMediaAfter(ctx context.Context, pageSize int, isLocal func(syncengine.MediaItem) bool) ([]syncengine.MediaItem, error) {
	if isLocal == nil {
		return source.ListMedia(ctx, pageSize)
	}
	if source.Media == nil || (len(source.PreloadedItems) == 0 && (source.Gallery == nil || source.ObjectID == "")) {
		return nil, errors.New("camera gallery source is not configured")
	}
	if pageSize <= 0 {
		pageSize = 24
	}
	urls := make(map[string]string)
	collectedReversed := make([]syncengine.MediaItem, 0)
	processEntry := func(entry lumixsync.GalleryItem) (bool, error) {
		entryItems, entryURLs, err := source.extractEntryItems(entry, urls)
		if err != nil {
			return false, err
		}
		if len(entryItems) == 0 {
			return false, nil
		}
		matched := false
		missing := make([]syncengine.MediaItem, 0, len(entryItems))
		for _, item := range entryItems {
			if isLocal(item) {
				matched = true
			} else {
				missing = append(missing, item)
			}
		}
		toAppend := entryItems
		if matched {
			toAppend = missing
		}
		for i := len(toAppend) - 1; i >= 0; i-- {
			item := toAppend[i]
			urls[item.ImageID] = entryURLs[item.ImageID]
			collectedReversed = append(collectedReversed, item)
		}
		return matched, nil
	}

	if len(source.PreloadedItems) > 0 {
		for i := len(source.PreloadedItems) - 1; i >= 0; i-- {
			hit, err := processEntry(source.PreloadedItems[i])
			if err != nil {
				return nil, err
			}
			if hit {
				break
			}
		}
	} else {
		maxEntries := source.MaxEntries
		if maxEntries <= 0 {
			maxEntries = 100000
		}
		type folder struct {
			id    string
			depth int
		}
		stack := []folder{{id: source.ObjectID}}
		seen := map[string]bool{source.ObjectID: true}
		scanned := 0
		anchorFound := false
		for len(stack) > 0 && !anchorFound {
			current := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if current.depth > 32 || scanned >= maxEntries {
				return nil, errors.New("gallery traversal limit exceeded")
			}
			probe, err := source.Gallery.Browse(ctx, current.id, 0, 1)
			if err != nil {
				return nil, err
			}
			total := probe.TotalMatches
			if total == 0 {
				continue
			}
			if probe.NumberReturned == 0 {
				return nil, errors.New("gallery returned an incomplete page")
			}
			folderBatches := make([][]lumixsync.GalleryContainer, 0)
			for endExclusive := total; endExclusive > 0 && !anchorFound; {
				if scanned >= maxEntries {
					return nil, errors.New("gallery traversal limit exceeded")
				}
				rawStart := endExclusive - pageSize
				if rawStart < 0 {
					rawStart = 0
				}
				rawCount := endExclusive - rawStart
				var page lumixsync.GalleryPage
				if rawStart == 0 && rawCount == 1 && probe.NumberReturned == 1 {
					page = probe
				} else {
					page, err = source.Gallery.Browse(ctx, current.id, rawStart, rawCount)
					if err != nil {
						return nil, err
					}
					if page.TotalMatches != total || rawStart+page.NumberReturned > total {
						return nil, errors.New("inconsistent gallery pagination")
					}
					if page.NumberReturned == 0 {
						return nil, errors.New("gallery returned an incomplete page")
					}
				}
				scanned += page.NumberReturned
				chunkItems := append([]lumixsync.GalleryItem(nil), page.Items...)
				chunkContainers := append([]lumixsync.GalleryContainer(nil), page.Containers...)
				got := page.NumberReturned
				for cursor := rawStart + got; cursor < endExclusive; {
					if scanned >= maxEntries {
						return nil, errors.New("gallery traversal limit exceeded")
					}
					rem := endExclusive - cursor
					nextPage, err := source.Gallery.Browse(ctx, current.id, cursor, rem)
					if err != nil {
						return nil, err
					}
					if nextPage.TotalMatches != total || cursor+nextPage.NumberReturned > total {
						return nil, errors.New("inconsistent gallery pagination")
					}
					if nextPage.NumberReturned == 0 {
						return nil, errors.New("gallery returned an incomplete page")
					}
					scanned += nextPage.NumberReturned
					chunkItems = append(chunkItems, nextPage.Items...)
					chunkContainers = append(chunkContainers, nextPage.Containers...)
					cursor += nextPage.NumberReturned
					if nextPage.NumberReturned < rem && nextPage.NumberReturned < pageSize {
						pageSize = nextPage.NumberReturned
					}
				}
				if got < rawCount && got < pageSize {
					pageSize = got
				}
				for _, container := range chunkContainers {
					if container.ID == "" || seen[container.ID] {
						return nil, errors.New("duplicate or cyclic gallery object")
					}
					seen[container.ID] = true
				}
				if len(chunkContainers) > 0 {
					folderBatches = append(folderBatches, chunkContainers)
				}
				for i := len(chunkItems) - 1; i >= 0; i-- {
					item := chunkItems[i]
					if item.ID == "" || seen[item.ID] {
						return nil, errors.New("duplicate or cyclic gallery object")
					}
					seen[item.ID] = true
					hit, err := processEntry(item)
					if err != nil {
						return nil, err
					}
					if hit {
						anchorFound = true
						break
					}
				}
				endExclusive = rawStart
			}
			if !anchorFound {
				for b := len(folderBatches) - 1; b >= 0; b-- {
					for _, container := range folderBatches[b] {
						stack = append(stack, folder{id: container.ID, depth: current.depth + 1})
					}
				}
			}
		}
	}

	for i, j := 0, len(collectedReversed)-1; i < j; i, j = i+1, j-1 {
		collectedReversed[i], collectedReversed[j] = collectedReversed[j], collectedReversed[i]
	}
	source.mu.Lock()
	source.urls = urls
	source.mu.Unlock()
	return collectedReversed, nil
}

func (source *Source) extractEntryItems(entry lumixsync.GalleryItem, existingURLs map[string]string) ([]syncengine.MediaItem, map[string]string, error) {
	if len(source.SelectedIDs) > 0 && !source.SelectedIDs[entry.ID] {
		return nil, nil, nil
	}
	recognized := false
	items := make([]syncengine.MediaItem, 0, len(entry.Resources))
	entryURLs := make(map[string]string, len(entry.Resources))
	for _, resource := range entry.Resources {
		kind := ""
		switch {
		case strings.Contains(resource.Protocol, "CAM_RAW_JPG"), strings.Contains(resource.Protocol, "CAM_HSP_RAW_JPG"):
			return nil, nil, errors.New("combined RAW/JPEG resource requires protocol verification")
		case strings.Contains(resource.Protocol, "CAM_HSP_RAW"), strings.Contains(resource.Protocol, "CAM_RAW"):
			recognized = true
			if source.IncludeRAW {
				kind = "raw"
			}
		case strings.Contains(resource.Protocol, "CAM_HSP_JPG"), strings.Contains(resource.Protocol, "CAM_ORG"):
			recognized = true
			kind = "image"
		case strings.Contains(resource.Protocol, "CAM_AVC_MP4"), strings.Contains(resource.Protocol, "CAM_AVC_MOV"), strings.Contains(resource.Protocol, "CAM_AVC_TS"), strings.Contains(resource.Protocol, "CAM_FOCUS_SELECT_MP4"):
			recognized = true
		}
		if kind == "" {
			continue
		}
		name := originalName(resource.Protocol)
		if name == "" || resource.Size <= 0 || strings.TrimSpace(resource.URL) == "" {
			return nil, nil, errors.New("camera resource lacks verified name, size, or URL")
		}
		trimmedURL := strings.TrimSpace(resource.URL)
		if err := source.Media.ValidateURL(trimmedURL); err != nil {
			return nil, nil, err
		}
		digest := sha256.Sum256([]byte(entry.ID + "\x00" + kind + "\x00" + name))
		id := hex.EncodeToString(digest[:])
		if _, exists := existingURLs[id]; exists {
			return nil, nil, errors.New("duplicate media identity")
		}
		if _, exists := entryURLs[id]; exists {
			return nil, nil, errors.New("duplicate media identity")
		}
		entryURLs[id] = trimmedURL
		items = append(items, syncengine.MediaItem{ImageID: id, OriginalFileName: name, DateWithMS: entry.Date, Size: resource.Size})
	}
	if !recognized {
		return nil, nil, errors.New("gallery item has no recognized original resource")
	}
	return items, entryURLs, nil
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
		log.Printf("open camera media failed (file=%s expected=%d): %v", item.OriginalFileName, item.Size, err)
		return nil, err
	}
	if response.ContentLength >= 0 && response.ContentLength != item.Size {
		got := response.ContentLength
		response.Body.Close()
		log.Printf("camera media length mismatch (file=%s expected=%d got=%d)", item.OriginalFileName, item.Size, got)
		return nil, fmt.Errorf("camera media length does not match gallery (expected %d, got %d)", item.Size, got)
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
