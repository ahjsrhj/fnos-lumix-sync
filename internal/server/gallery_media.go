package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	nasThumbMaxDimension = 512
	maxNASPreviewBytes   = 64 << 20
	maxNASRW2HeaderBytes = 256 << 10
)

func verifyNASRegularFile(targetDir, filePath string) (string, os.FileInfo, error) {
	if strings.TrimSpace(targetDir) == "" || strings.TrimSpace(filePath) == "" {
		return "", nil, os.ErrNotExist
	}
	cleanTarget := filepath.Clean(targetDir)
	cleanPath := filepath.Clean(filePath)
	rel, err := filepath.Rel(cleanTarget, cleanPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", nil, errors.New("path escapes target directory")
	}
	info, err := os.Lstat(cleanPath)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", nil, os.ErrNotExist
	}
	if !isWithinRoot(cleanPath, cleanTarget) {
		return "", nil, errors.New("resolved path escapes target directory")
	}
	return cleanPath, info, nil
}

func readNASMedia(ctx context.Context, sem chan struct{}, targetDir, filePath string, isRAW bool, size string) ([]byte, string, error) {
	cleanPath, info, err := verifyNASRegularFile(targetDir, filePath)
	if err != nil {
		return nil, "", err
	}

	var raw []byte
	fallbackOrientation := 1

	if isRAW {
		raw, fallbackOrientation, err = extractRW2PreviewJPEG(cleanPath)
		if err != nil {
			return nil, "", err
		}
	} else {
		if info.Size() > maxNASPreviewBytes {
			return nil, "", errors.New("nas image exceeds size limit")
		}
		f, openErr := os.Open(cleanPath)
		if openErr != nil {
			return nil, "", openErr
		}
		raw, err = io.ReadAll(io.LimitReader(f, maxNASPreviewBytes+1))
		_ = f.Close()
		if err != nil || len(raw) == 0 || len(raw) > maxNASPreviewBytes {
			return nil, "", errors.New("failed to read nas image")
		}
	}

	if size == "preview" {
		contentType := detectImageContentType(raw)
		if isRAW && contentType == "image/jpeg" && fallbackOrientation >= 2 && fallbackOrientation <= 8 {
			if parseJPEGExifOrientation(raw) <= 1 {
				if rotated, ok := applyJPEGOrientation(raw, fallbackOrientation); ok {
					raw = rotated
				}
			}
		}
		return raw, contentType, nil
	}

	// Thumbnail generation: throttle concurrent CPU-bound JPEG decodes.
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
		defer func() { <-sem }()
	}
	thumbData, contentType := buildNASThumbnail(raw, fallbackOrientation, nasThumbMaxDimension)
	return thumbData, contentType, nil
}

func detectImageContentType(data []byte) string {
	if len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8 {
		return "image/jpeg"
	}
	ct := http.DetectContentType(data)
	if ct == "" {
		return "application/octet-stream"
	}
	return ct
}

func buildNASThumbnail(raw []byte, fallbackOrientation int, maxDim int) ([]byte, string) {
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return raw, detectImageContentType(raw)
	}
	orientation := parseJPEGExifOrientation(raw)
	if orientation <= 1 && fallbackOrientation >= 2 && fallbackOrientation <= 8 {
		orientation = fallbackOrientation
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return raw, "image/jpeg"
	}
	if cfg.Width <= maxDim && cfg.Height <= maxDim && (orientation <= 1 || orientation > 8) {
		return raw, "image/jpeg"
	}
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, "image/jpeg"
	}
	var img image.Image = src
	if cfg.Width > maxDim || cfg.Height > maxDim {
		img = downscaleImage(src, maxDim)
	}
	if orientation >= 2 && orientation <= 8 {
		if oriented := orientImage(img, orientation); oriented != nil {
			img = oriented
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 82}); err != nil {
		return raw, "image/jpeg"
	}
	return out.Bytes(), "image/jpeg"
}

func downscaleImage(src image.Image, maxDim int) *image.RGBA {
	bounds := src.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	var dstW, dstH int
	if srcW >= srcH {
		dstW = maxDim
		dstH = (srcH*maxDim + srcW/2) / srcW
	} else {
		dstH = maxDim
		dstW = (srcW*maxDim + srcH/2) / srcH
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	ycbcr, isYCbCr := src.(*image.YCbCr)

	for dy := 0; dy < dstH; dy++ {
		sy0 := (dy * srcH) / dstH
		sy1 := ((dy + 1) * srcH) / dstH
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > srcH {
			sy1 = srcH
		}
		yMid := sy0 + (sy1-sy0)/2
		ySamples := [2]int{bounds.Min.Y + sy0, bounds.Min.Y + yMid}
		yCount := 2
		if ySamples[0] == ySamples[1] {
			yCount = 1
		}

		for dx := 0; dx < dstW; dx++ {
			sx0 := (dx * srcW) / dstW
			sx1 := ((dx + 1) * srcW) / dstW
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > srcW {
				sx1 = srcW
			}
			xMid := sx0 + (sx1-sx0)/2
			xSamples := [2]int{bounds.Min.X + sx0, bounds.Min.X + xMid}
			xCount := 2
			if xSamples[0] == xSamples[1] {
				xCount = 1
			}

			var rSum, gSum, bSum, count uint32
			if isYCbCr {
				for yi := 0; yi < yCount; yi++ {
					y := ySamples[yi]
					for xi := 0; xi < xCount; xi++ {
						x := xSamples[xi]
						yy := ycbcr.Y[ycbcr.YOffset(x, y)]
						ci := ycbcr.COffset(x, y)
						r, g, b := color.YCbCrToRGB(yy, ycbcr.Cb[ci], ycbcr.Cr[ci])
						rSum += uint32(r)
						gSum += uint32(g)
						bSum += uint32(b)
						count++
					}
				}
			} else {
				for yi := 0; yi < yCount; yi++ {
					y := ySamples[yi]
					for xi := 0; xi < xCount; xi++ {
						x := xSamples[xi]
						r, g, b, _ := src.At(x, y).RGBA()
						rSum += r >> 8
						gSum += g >> 8
						bSum += b >> 8
						count++
					}
				}
			}
			off := dst.PixOffset(dx, dy)
			dst.Pix[off+0] = uint8(rSum / count)
			dst.Pix[off+1] = uint8(gSum / count)
			dst.Pix[off+2] = uint8(bSum / count)
			dst.Pix[off+3] = 255
		}
	}
	return dst
}

// parseJPEGExifOrientation reads EXIF IFD0 Orientation (tag 0x0112) from a JPEG byte slice.
func parseJPEGExifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return 1
		}
		for pos < len(data) && data[pos] == 0xFF {
			pos++
		}
		if pos >= len(data) {
			return 1
		}
		marker := data[pos]
		pos++
		// SOS / EOI mark end of metadata headers.
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		// Standalone markers without length.
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if pos+2 > len(data) {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(data) {
			return 1
		}
		if marker == 0xE1 && segLen >= 8 {
			payload := data[pos+2 : pos+segLen]
			if bytes.HasPrefix(payload, []byte("Exif\x00\x00")) {
				return parseTIFFOrientation(payload[6:])
			}
		}
		pos += segLen
	}
	return 1
}

func parseTIFFOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	magic := order.Uint16(tiff[2:4])
	if magic != 0x002A && magic != 0x0055 {
		return 1
	}
	ifdOffset := int(order.Uint32(tiff[4:8]))
	if ifdOffset < 8 || ifdOffset+2 > len(tiff) {
		return 1
	}
	entryCount := int(order.Uint16(tiff[ifdOffset : ifdOffset+2]))
	for i := 0; i < entryCount; i++ {
		off := ifdOffset + 2 + i*12
		if off+12 > len(tiff) {
			break
		}
		tag := order.Uint16(tiff[off : off+2])
		typ := order.Uint16(tiff[off+2 : off+4])
		count := order.Uint32(tiff[off+4 : off+8])
		if tag == 0x0112 && typ == 3 && count == 1 {
			val := int(order.Uint16(tiff[off+8 : off+10]))
			if val >= 1 && val <= 8 {
				return val
			}
			return 1
		}
	}
	return 1
}

// extractRW2PreviewJPEG extracts the embedded preview JPEG (Panasonic tag 0x002E JpgFromRaw)
// and IFD0 orientation (tag 0x0112) from a Panasonic .RW2 file.
func extractRW2PreviewJPEG(path string) ([]byte, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 1, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, 1, err
	}
	fileSize := info.Size()
	headerLen := int64(maxNASRW2HeaderBytes)
	if fileSize < headerLen {
		headerLen = fileSize
	}
	if headerLen < 16 {
		return nil, 1, errors.New("rw2 file too small")
	}
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, 1, err
	}
	var order binary.ByteOrder
	switch string(header[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return nil, 1, errors.New("not a valid rw2 tiff header")
	}
	magic := order.Uint16(header[2:4])
	if magic != 0x0055 && magic != 0x002A {
		return nil, 1, errors.New("unsupported raw header magic")
	}
	ifdOffset := int(order.Uint32(header[4:8]))
	if ifdOffset < 8 || ifdOffset+2 > len(header) {
		return nil, 1, errors.New("invalid rw2 ifd offset")
	}
	entryCount := int(order.Uint16(header[ifdOffset : ifdOffset+2]))

	var jpgOffset, jpgLen int64
	orientation := 1
	for i := 0; i < entryCount; i++ {
		off := ifdOffset + 2 + i*12
		if off+12 > len(header) {
			break
		}
		tag := order.Uint16(header[off : off+2])
		typ := order.Uint16(header[off+2 : off+4])
		count := order.Uint32(header[off+4 : off+8])
		val := order.Uint32(header[off+8 : off+12])
		switch tag {
		case 0x002E: // Panasonic JpgFromRaw
			if (typ == 7 || typ == 1) && count > 4 {
				jpgLen = int64(count)
				jpgOffset = int64(val)
			}
		case 0x0112: // Orientation
			if typ == 3 && count == 1 {
				o := int(order.Uint16(header[off+8 : off+10]))
				if o >= 1 && o <= 8 {
					orientation = o
				}
			}
		}
	}
	if jpgLen <= 0 || jpgOffset <= 0 || jpgLen > maxNASPreviewBytes || jpgOffset+jpgLen > fileSize {
		return nil, 1, errors.New("rw2 embedded jpeg not found")
	}
	jpegBytes := make([]byte, jpgLen)
	if _, err := f.ReadAt(jpegBytes, jpgOffset); err != nil {
		return nil, 1, err
	}
	if len(jpegBytes) < 2 || jpegBytes[0] != 0xFF || jpegBytes[1] != 0xD8 {
		return nil, 1, errors.New("rw2 embedded preview is not jpeg")
	}
	return jpegBytes, orientation, nil
}
