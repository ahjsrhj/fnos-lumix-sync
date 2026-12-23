package lumixsync

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type MediaResource struct {
	URL      string `xml:",chardata"`
	Protocol string `xml:"protocolInfo,attr"`
	Size     int64  `xml:"size,attr"`
}

type GalleryItem struct {
	ID        string          `xml:"id,attr"`
	Title     string          `xml:"title"`
	Date      string          `xml:"date"`
	Class     string          `xml:"class"`
	Resources []MediaResource `xml:"res"`
}

type GalleryContainer struct {
	ID    string `xml:"id,attr"`
	Title string `xml:"title"`
}
type GalleryPage struct {
	Items          []GalleryItem
	Containers     []GalleryContainer
	NumberReturned int
	TotalMatches   int
}

type UPnPError struct {
	HTTPStatus  int
	Code        int
	Description string
}

func (e *UPnPError) Error() string {
	if e.Code > 0 {
		return fmt.Sprintf("gallery returned HTTP %d (UPnP %d: %s)", e.HTTPStatus, e.Code, e.Description)
	}
	return fmt.Sprintf("gallery returned HTTP %d", e.HTTPStatus)
}

type GalleryClient struct {
	origin      *url.URL
	controlPath string
	client      *http.Client
	io          *CameraIO
}

func NewGalleryClient(origin string, client *http.Client) (*GalleryClient, error) {
	return NewGalleryClientWithPath(origin, "/Server0/CDS_control", client)
}

func NewGalleryClientWithPath(origin, controlPath string, client *http.Client) (*GalleryClient, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, errors.New("invalid camera origin")
	}
	path := "/Server0/CDS_control"
	if trimmed := strings.TrimSpace(controlPath); trimmed != "" {
		if strings.HasPrefix(trimmed, "/") {
			path = trimmed
		} else if parsedControl, parseErr := url.Parse(trimmed); parseErr == nil && parsedControl.Path != "" && strings.EqualFold(parsedControl.Host, parsed.Host) {
			path = parsedControl.Path
		}
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	copyClient = *WithTracing(&copyClient, "dlna")
	return &GalleryClient{origin: parsed, controlPath: path, client: &copyClient}, nil
}

// SetCameraIO installs the per-camera request coordinator shared with cam.cgi
// and media transfers.
func (gallery *GalleryClient) SetCameraIO(io *CameraIO) {
	gallery.io = io
}

func (gallery *GalleryClient) Browse(ctx context.Context, objectID string, start, count int) (GalleryPage, error) {
	if objectID == "" || len(objectID) > 256 || start < 0 || count < 1 || count > 500 {
		return GalleryPage{}, errors.New("invalid gallery page request")
	}
	var page GalleryPage
	err := gallery.io.Do(ctx, func(lockedCtx context.Context) error {
		var browseErr error
		page, browseErr = gallery.browse(lockedCtx, objectID, start, count)
		return browseErr
	})
	return page, err
}

func (gallery *GalleryClient) browse(ctx context.Context, objectID string, start, count int) (GalleryPage, error) {
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(objectID)); err != nil {
		return GalleryPage{}, errors.New("invalid object ID")
	}
	body := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:Browse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1" xmlns:pana="urn:schemas-panasonic-com:pana"><ObjectID>%s</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>*</Filter><StartingIndex>%d</StartingIndex><RequestedCount>%d</RequestedCount><SortCriteria></SortCriteria><pana:X_FromCP>LumixLink2.0</pana:X_FromCP></u:Browse></s:Body></s:Envelope>`, escaped.String(), start, count)
	endpoint := *gallery.origin
	endpoint.Path = gallery.controlPath
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(body))
	if err != nil {
		return GalleryPage{}, errors.New("invalid gallery request")
	}
	request.Header.Set("User-Agent", "Panasonic MIL DLNA CP UPnP/1.0")
	request.Header.Set("Accept-Charset", "UTF-8")
	request.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	request.Header.Set("SOAPAction", "urn:schemas-upnp-org:service:ContentDirectory:1#Browse")
	response, err := gallery.client.Do(request)
	if err != nil {
		DefaultLogHub().Error("dlna", "图库 Browse 请求失败", map[string]string{
			"endpoint": redactURL(endpoint.String()),
			"objectId": SanitizeLogValue(objectID),
			"start":    fmt.Sprintf("%d", start),
			"count":    fmt.Sprintf("%d", count),
			"error":    DescribeNetError(err),
			"ctx":      DescribeError(ctx.Err()),
		})
		if ctxErr := ctx.Err(); ctxErr != nil {
			return GalleryPage{}, fmt.Errorf("gallery request failed: %w", ctxErr)
		}
		return GalleryPage{}, fmt.Errorf("gallery request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		DefaultLogHub().Warn("dlna", "图库 Browse 返回非 200", map[string]string{
			"endpoint": redactURL(endpoint.String()),
			"objectId": SanitizeLogValue(objectID),
			"status":   response.Status,
			"body":     SanitizeBody(string(errBody), 400),
		})
		return GalleryPage{}, parseUPnPFault(response.StatusCode, errBody)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 {
		return GalleryPage{}, errors.New("invalid gallery response")
	}
	var envelope struct {
		Body struct {
			Response struct {
				Result string `xml:"Result"`
				Number string `xml:"NumberReturned"`
				Total  string `xml:"TotalMatches"`
			} `xml:"BrowseResponse"`
		} `xml:"Body"`
	}
	if xml.Unmarshal(data, &envelope) != nil {
		return GalleryPage{}, errors.New("invalid gallery response")
	}
	result := envelope.Body.Response
	number, err := strconv.Atoi(strings.TrimSpace(result.Number))
	if err != nil || number < 0 || number > count {
		return GalleryPage{}, errors.New("invalid gallery page count")
	}
	total, err := strconv.Atoi(strings.TrimSpace(result.Total))
	if err != nil || total < 0 {
		return GalleryPage{}, errors.New("invalid gallery total")
	}
	var entries struct {
		XMLName    xml.Name           `xml:"DIDL-Lite"`
		Items      []GalleryItem      `xml:"item"`
		Containers []GalleryContainer `xml:"container"`
	}
	if xml.Unmarshal([]byte(result.Result), &entries) != nil || len(entries.Items)+len(entries.Containers) != number {
		return GalleryPage{}, errors.New("invalid gallery entries")
	}
	DefaultLogHub().Debug("dlna", "图库 Browse 成功", map[string]string{
		"objectId":   SanitizeLogValue(objectID),
		"start":      fmt.Sprintf("%d", start),
		"returned":   fmt.Sprintf("%d", number),
		"total":      fmt.Sprintf("%d", total),
		"items":      fmt.Sprintf("%d", len(entries.Items)),
		"containers": fmt.Sprintf("%d", len(entries.Containers)),
	})
	return GalleryPage{Items: entries.Items, Containers: entries.Containers, NumberReturned: number, TotalMatches: total}, nil
}

func (gallery *GalleryClient) ListChildren(ctx context.Context, objectID string, pageSize, maxEntries int) (GalleryPage, error) {
	if pageSize < 1 || pageSize > 500 || maxEntries < 1 {
		return GalleryPage{}, errors.New("invalid gallery limits")
	}
	var all GalleryPage
	seen := make(map[string]bool)
	for start := 0; ; {
		page, err := gallery.Browse(ctx, objectID, start, pageSize)
		if err != nil {
			return GalleryPage{}, err
		}
		if page.TotalMatches > maxEntries || start+page.NumberReturned > page.TotalMatches || (start > 0 && page.TotalMatches != all.TotalMatches) {
			return GalleryPage{}, errors.New("inconsistent gallery pagination")
		}
		for _, item := range page.Items {
			if item.ID == "" || seen[item.ID] {
				return GalleryPage{}, errors.New("duplicate or empty gallery object ID")
			}
			seen[item.ID] = true
		}
		for _, container := range page.Containers {
			if container.ID == "" || seen[container.ID] {
				return GalleryPage{}, errors.New("duplicate or empty gallery object ID")
			}
			seen[container.ID] = true
		}
		all.Items = append(all.Items, page.Items...)
		all.Containers = append(all.Containers, page.Containers...)
		all.TotalMatches = page.TotalMatches
		all.NumberReturned += page.NumberReturned
		start += page.NumberReturned
		if start == page.TotalMatches {
			return all, nil
		}
		if page.NumberReturned == 0 {
			return GalleryPage{}, errors.New("gallery returned an incomplete page")
		}
	}
}

// DestroyObject invokes UPnP ContentDirectory:1#DestroyObject to delete a media object from the camera,
// matching Panasonic libdlnaCore.so DM_CDS_DestroyObject.
func (gallery *GalleryClient) DestroyObject(ctx context.Context, objectID string) error {
	if objectID == "" || len(objectID) > 256 {
		return errors.New("invalid gallery object ID")
	}
	return gallery.io.Do(ctx, func(lockedCtx context.Context) error {
		return gallery.destroyObject(lockedCtx, objectID)
	})
}

func (gallery *GalleryClient) destroyObject(ctx context.Context, objectID string) error {
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(objectID)); err != nil {
		return errors.New("invalid object ID")
	}
	body := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:DestroyObject xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><ObjectID>%s</ObjectID></u:DestroyObject></s:Body></s:Envelope>`, escaped.String())
	endpoint := *gallery.origin
	endpoint.Path = gallery.controlPath
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), strings.NewReader(body))
	if err != nil {
		return errors.New("invalid gallery delete request")
	}
	request.Header.Set("User-Agent", "Panasonic MIL DLNA CP UPnP/1.0")
	request.Header.Set("Accept-Charset", "UTF-8")
	request.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	request.Header.Set("SOAPAction", `"urn:schemas-upnp-org:service:ContentDirectory:1#DestroyObject"`)
	response, err := gallery.client.Do(request)
	if err != nil {
		return errors.New("gallery delete request failed")
	}
	defer response.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 65537))
	if response.StatusCode != http.StatusOK {
		return parseUPnPFault(response.StatusCode, data)
	}
	if readErr != nil || len(data) > 65536 {
		return errors.New("invalid gallery delete response")
	}
	if fault := extractUPnPFault(response.StatusCode, data); fault != nil {
		return fault
	}
	return nil
}

func parseUPnPFault(status int, body []byte) *UPnPError {
	if fault := extractUPnPFault(status, body); fault != nil {
		return fault
	}
	return &UPnPError{HTTPStatus: status}
}

func extractUPnPFault(status int, body []byte) *UPnPError {
	var fault struct {
		Body struct {
			Fault struct {
				Detail struct {
					Error struct {
						Code        int    `xml:"errorCode"`
						Description string `xml:"errorDescription"`
					} `xml:"UPnPError"`
				} `xml:"detail"`
			} `xml:"Fault"`
		} `xml:"Body"`
	}
	if xml.Unmarshal(body, &fault) == nil && fault.Body.Fault.Detail.Error.Code > 0 {
		return &UPnPError{
			HTTPStatus:  status,
			Code:        fault.Body.Fault.Detail.Error.Code,
			Description: strings.TrimSpace(fault.Body.Fault.Detail.Error.Description),
		}
	}
	return nil
}
