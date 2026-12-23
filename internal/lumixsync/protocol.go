package lumixsync

import "strings"

// MediaProtocolKind classifies the Panasonic-specific resource protocol values
// carried in DLNA protocolInfo attributes. Both gallery browsing and sync
// discovery use this classifier so their media recognition cannot drift apart.
type MediaProtocolKind uint8

const (
	MediaProtocolUnknown MediaProtocolKind = iota
	MediaProtocolThumbnail
	MediaProtocolPreview
	MediaProtocolCombinedRAWJPEG
	MediaProtocolRAW
	MediaProtocolJPEG
	MediaProtocolVideo
)

// ClassifyMediaProtocol recognizes camera media resources in the same order
// required to disambiguate combined RAW+JPEG resources before individual RAW
// and JPEG resources.
func ClassifyMediaProtocol(protocol string) MediaProtocolKind {
	mime, additional := splitProtocolInfo(protocol)
	if token := panasonicPNToken(additional); token != "" {
		if kind := classifyPanasonicPN(token); kind != MediaProtocolUnknown {
			return kind
		}
	}
	if strings.HasPrefix(strings.ToLower(mime), "video/") {
		return MediaProtocolVideo
	}
	return MediaProtocolUnknown
}

func splitProtocolInfo(protocol string) (mime string, additional string) {
	parts := strings.SplitN(protocol, ":", 4)
	if len(parts) == 4 {
		return strings.TrimSpace(parts[2]), parts[3]
	}
	if len(parts) == 3 {
		return strings.TrimSpace(parts[2]), ""
	}
	return "", protocol
}

func panasonicPNToken(additional string) string {
	var bareTokens []string
	for _, raw := range strings.Split(additional, ";") {
		field := strings.TrimSpace(raw)
		if field == "" {
			continue
		}
		key, value, hasValue := strings.Cut(field, "=")
		if !hasValue {
			bareTokens = append(bareTokens, field)
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "PANASONIC.COM_PN") {
			value = strings.Trim(strings.TrimSpace(value), "'\"")
			if value != "" {
				return value
			}
		}
	}
	return strings.Join(bareTokens, ";")
}

func classifyPanasonicPN(token string) MediaProtocolKind {
	upper := strings.ToUpper(token)
	switch {
	case strings.Contains(upper, "CAM_TN"):
		return MediaProtocolThumbnail
	case strings.Contains(upper, "CAM_LRGTN"):
		return MediaProtocolPreview
	case strings.Contains(upper, "CAM_HSP_RAW_JPG"), strings.Contains(upper, "CAM_RAW_JPG"):
		return MediaProtocolCombinedRAWJPEG
	case strings.Contains(upper, "CAM_HSP_RAW"), strings.Contains(upper, "CAM_RAW"):
		return MediaProtocolRAW
	case strings.Contains(upper, "CAM_HSP_JPG"), strings.Contains(upper, "CAM_ORG"):
		return MediaProtocolJPEG
	case strings.Contains(upper, "CAM_AVC_MP4"),
		strings.Contains(upper, "CAM_AVC_MOV"),
		strings.Contains(upper, "CAM_AVC_TS"),
		strings.Contains(upper, "CAM_FOCUS_SELECT_MP4"):
		return MediaProtocolVideo
	default:
		return MediaProtocolUnknown
	}
}

// ExtractOriginalFileName returns the OriginalFileName parameter embedded in a
// Panasonic protocolInfo value.
func ExtractOriginalFileName(protocol string) string {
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
