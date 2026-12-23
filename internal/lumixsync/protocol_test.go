package lumixsync

import "testing"

func TestClassifyMediaProtocol(t *testing.T) {
	tests := []struct {
		name     string
		protocol string
		want     MediaProtocolKind
	}{
		{name: "thumbnail", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_TN", want: MediaProtocolThumbnail},
		{name: "preview", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_LRGTN", want: MediaProtocolPreview},
		{name: "combined raw jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_RAW_JPG;OriginalFileName='P1.JPG'", want: MediaProtocolCombinedRAWJPEG},
		{name: "hsp combined raw jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_HSP_RAW_JPG;OriginalFileName='P1.JPG'", want: MediaProtocolCombinedRAWJPEG},
		{name: "raw", protocol: "http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='P1.RW2'", want: MediaProtocolRAW},
		{name: "hsp raw", protocol: "http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_HSP_RAW;OriginalFileName='P1.RW2'", want: MediaProtocolRAW},
		{name: "jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='P1.JPG'", want: MediaProtocolJPEG},
		{name: "hsp jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_HSP_JPG;OriginalFileName='P1.JPG'", want: MediaProtocolJPEG},
		{name: "avc mp4", protocol: "http-get:*:video/mp4:PANASONIC.COM_PN=CAM_AVC_MP4;OriginalFileName='P1.MP4'", want: MediaProtocolVideo},
		{name: "avc mov", protocol: "http-get:*:video/quicktime:PANASONIC.COM_PN=CAM_AVC_MOV;OriginalFileName='P1.MOV'", want: MediaProtocolVideo},
		{name: "avc ts", protocol: "http-get:*:video/mp2t:PANASONIC.COM_PN=CAM_AVC_TS;OriginalFileName='P1.TS'", want: MediaProtocolVideo},
		{name: "focus select mp4", protocol: "http-get:*:video/mp4:PANASONIC.COM_PN=CAM_FOCUS_SELECT_MP4;OriginalFileName='P1.MP4'", want: MediaProtocolVideo},
		{name: "video mime fallback", protocol: "http-get:*:VIDEO/MP4:application/octet-stream;OriginalFileName='P1.MP4'", want: MediaProtocolVideo},
		{name: "generic jpeg mime", protocol: "http-get:*:image/jpeg:*", want: MediaProtocolUnknown},
		{name: "filename CAM_TN does not override jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='CAM_TN_INTRO.MP4'", want: MediaProtocolJPEG},
		{name: "filename CAM_LRGTN does not override raw", protocol: "http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='CAM_LRGTN_INTRO.JPG'", want: MediaProtocolRAW},
		{name: "filename CAM_RAW does not override jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='CAM_RAW_INTRO.RW2'", want: MediaProtocolJPEG},
		{name: "filename CAM_ORG does not override combined raw jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_RAW_JPG;OriginalFileName='CAM_ORG_INTRO.JPG'", want: MediaProtocolCombinedRAWJPEG},
		{name: "filename CAM_ORG does not override raw", protocol: "http-get:*:application/octet-stream:PANASONIC.COM_PN=CAM_RAW;OriginalFileName='CAM_ORG_INTRO.JPG'", want: MediaProtocolRAW},
		{name: "filename CAM_AVC_MP4 does not override jpeg", protocol: "http-get:*:image/jpeg:PANASONIC.COM_PN=CAM_ORG;OriginalFileName='CAM_AVC_MP4_INTRO.MP4'", want: MediaProtocolJPEG},
		{name: "original filename without PN is ignored", protocol: "http-get:*:image/jpeg:OriginalFileName='CAM_TN_INTRO.MP4'", want: MediaProtocolUnknown},
		{name: "non PN attributes are ignored", protocol: "http-get:*:image/jpeg:OriginalFileName='CAM_ORG.JPG';X-NAME=CAM_TN", want: MediaProtocolUnknown},
		{name: "PN after quoted filename with colon", protocol: "http-get:*:video/mp4:OriginalFileName='CAM_RAW:CLIP.MP4';PANASONIC.COM_PN=CAM_AVC_MP4", want: MediaProtocolVideo},
		{name: "PN key is case insensitive", protocol: "http-get:*:image/jpeg:panasonic.com_pn=CAM_ORG;OriginalFileName='CAM_TN.JPG'", want: MediaProtocolJPEG},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ClassifyMediaProtocol(test.protocol); got != test.want {
				t.Fatalf("ClassifyMediaProtocol(%q) = %v, want %v", test.protocol, got, test.want)
			}
		})
	}
}

func TestExtractOriginalFileName(t *testing.T) {
	if got := ExtractOriginalFileName("x;OriginalFileName='photo.jpg';other"); got != "photo.jpg" {
		t.Fatal(got)
	}
	if got := ExtractOriginalFileName("x;OriginalFileName='unclosed"); got != "" {
		t.Fatal(got)
	}
}
