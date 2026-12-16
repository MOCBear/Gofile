package appearance

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
)

type imageLimit struct {
	label     string
	maxBytes  int
	maxSide   int
	maxPixels int64
}

var (
	backgroundLimit = imageLimit{label: "背景图片", maxBytes: MaxBackgroundBytes, maxSide: MaxBackgroundSide, maxPixels: MaxBackgroundPixels}
	brandLimit      = imageLimit{label: "品牌图片", maxBytes: MaxBrandImageBytes, maxSide: MaxBrandSide, maxPixels: MaxBrandPixels}
)

// ValidateBackgroundImage 验证并返回背景图片的实际媒体类型。
func ValidateBackgroundImage(data []byte) (string, error) {
	return inspectImage(data, backgroundLimit)
}

// ValidateBrandImage 验证品牌图标。网站图标与应用图标使用同一组限制。
func ValidateBrandImage(data []byte) (string, error) {
	return inspectImage(data, brandLimit)
}

func inspectImage(data []byte, limit imageLimit) (string, error) {
	if len(data) == 0 {
		return "", badRequest("图片内容为空")
	}
	if len(data) > limit.maxBytes {
		return "", clientError(http.StatusRequestEntityTooLarge, fmt.Sprintf("%s不能超过 %d MiB", limit.label, limit.maxBytes>>20))
	}
	contentType := http.DetectContentType(data)
	var width, height int
	var err error
	switch contentType {
	case ContentPNG, ContentJPEG:
		var config image.Config
		config, _, err = image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return "", badRequest("图片内容损坏或格式不正确")
		}
		width, height = config.Width, config.Height
	case ContentWebP:
		width, height, err = webpDimensions(data)
		if err != nil {
			return "", badRequest("图片内容损坏或格式不正确")
		}
	default:
		return "", clientError(http.StatusUnsupportedMediaType, "仅支持 PNG、JPEG 或 WebP 图片")
	}
	if width <= 0 || height <= 0 {
		return "", badRequest("图片尺寸无效")
	}
	if width > limit.maxSide || height > limit.maxSide || int64(width)*int64(height) > limit.maxPixels {
		return "", badRequest(fmt.Sprintf("%s尺寸过大，单边不能超过 %d 像素且总像素不能超过 %d 万", limit.label, limit.maxSide, limit.maxPixels/10000))
	}
	return contentType, nil
}

func contentExtension(contentType string) string {
	switch contentType {
	case ContentPNG:
		return "png"
	case ContentJPEG:
		return "jpg"
	case ContentWebP:
		return "webp"
	default:
		return ""
	}
}

func contentID(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:16])
}

// webpDimensions 只读取 WebP 头部，不进行整图解码。
func webpDimensions(data []byte) (int, int, error) {
	if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, errors.New("WebP 头无效")
	}
	for offset := 12; offset+8 <= len(data); {
		chunk := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		if size < 0 || offset+8+size > len(data) || offset+8+size < offset+8 {
			return 0, 0, errors.New("WebP 块越界")
		}
		body := data[offset+8 : offset+8+size]
		switch chunk {
		case "VP8X":
			if len(body) < 10 {
				return 0, 0, errors.New("WebP VP8X 头不完整")
			}
			width := 1 + readUint24LE(body[4:7])
			height := 1 + readUint24LE(body[7:10])
			return width, height, nil
		case "VP8 ":
			if len(body) < 10 || !bytes.Equal(body[3:6], []byte{0x9d, 0x01, 0x2a}) {
				return 0, 0, errors.New("WebP 帧头无效")
			}
			width := int(binary.LittleEndian.Uint16(body[6:8]) & 0x3fff)
			height := int(binary.LittleEndian.Uint16(body[8:10]) & 0x3fff)
			if width == 0 || height == 0 {
				return 0, 0, errors.New("WebP 尺寸无效")
			}
			return width, height, nil
		case "VP8L":
			if len(body) < 5 || body[0] != 0x2f {
				return 0, 0, errors.New("WebP 无损头部无效")
			}
			bits := binary.LittleEndian.Uint32(body[1:5])
			return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, nil
		}
		offset += 8 + size
		if size%2 == 1 {
			offset++
		}
	}
	return 0, 0, errors.New("WebP 缺少尺寸信息")
}

func readUint24LE(value []byte) int {
	return int(value[0]) | int(value[1])<<8 | int(value[2])<<16
}
