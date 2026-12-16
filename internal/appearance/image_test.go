package appearance

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"testing"
)

func pngForTest(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestImageValidation(t *testing.T) {
	if contentType, err := ValidateBackgroundImage(pngForTest(t, 8, 8)); err != nil || contentType != ContentPNG {
		t.Fatalf("valid PNG rejected: %q %v", contentType, err)
	}
	var jpegBuffer bytes.Buffer
	if err := jpeg.Encode(&jpegBuffer, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	if contentType, err := ValidateBackgroundImage(jpegBuffer.Bytes()); err != nil || contentType != ContentJPEG {
		t.Fatalf("valid JPEG rejected: %q %v", contentType, err)
	}
	if _, err := ValidateBackgroundImage([]byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>")); err == nil {
		t.Fatal("SVG accepted")
	}
	if _, err := ValidateBackgroundImage([]byte("not an image")); err == nil {
		t.Fatal("plain text accepted")
	}
	if _, err := ValidateBackgroundImage(nil); err == nil {
		t.Fatal("empty image accepted")
	}
	tooBig := append(append([]byte{}, pngForTest(t, 8, 8)...), make([]byte, MaxBackgroundBytes)...)
	_, err := ValidateBackgroundImage(tooBig)
	var public *ClientError
	if !asClientError(err, &public) || public.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized image status=%v err=%v", public, err)
	}
}

func asClientError(err error, target **ClientError) bool {
	if err == nil {
		return false
	}
	public, ok := err.(*ClientError)
	if ok {
		*target = public
	}
	return ok
}

func TestWebPDimensions(t *testing.T) {
	makeWebP := func(chunk string, body []byte) []byte {
		size := len(body)
		data := make([]byte, 12+8+size)
		copy(data[0:4], "RIFF")
		copy(data[8:12], "WEBP")
		copy(data[12:16], chunk)
		data[16] = byte(size)
		data[17] = byte(size >> 8)
		data[18] = byte(size >> 16)
		data[19] = byte(size >> 24)
		copy(data[20:], body)
		return data
	}
	lossyBody := make([]byte, 10)
	copy(lossyBody[3:6], []byte{0x9d, 0x01, 0x2a})
	lossyBody[6] = 0x40
	lossyBody[7] = 0x01
	lossyBody[8] = 0x20
	lossyBody[9] = 0x01
	data := makeWebP("VP8 ", lossyBody)
	width, height, err := webpDimensions(data)
	if err != nil || width != 320 || height != 288 {
		t.Fatalf("lossy dimensions=%dx%d err=%v", width, height, err)
	}
	contentType, err := ValidateBackgroundImage(data)
	if err != nil || contentType != ContentWebP {
		t.Fatalf("valid WebP header rejected: %q %v", contentType, err)
	}
	lossless := makeWebP("VP8L", []byte{0x2f, 0xff, 0xff, 0xff, 0xff})
	if width, height, err = webpDimensions(lossless); err != nil || width != 16384 || height != 16384 {
		t.Fatalf("lossless dimensions=%dx%d err=%v", width, height, err)
	}
	extended := makeWebP("VP8X", []byte{0, 0, 0, 0, 0x00, 0x08, 0x00, 0x00, 0x08, 0x00})
	if width, height, err = webpDimensions(extended); err != nil || width != 2049 || height != 2049 {
		t.Fatalf("extended dimensions=%dx%d err=%v", width, height, err)
	}
}

func TestImageDimensionLimits(t *testing.T) {
	makeWebP := func(width, height int) []byte {
		body := []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
		body[4], body[5], body[6] = byte((width-1)&0xff), byte((width-1)>>8), byte((width-1)>>16)
		body[7], body[8], body[9] = byte((height-1)&0xff), byte((height-1)>>8), byte((height-1)>>16)
		data := make([]byte, 12+8+len(body))
		copy(data[0:4], "RIFF")
		copy(data[8:12], "WEBP")
		copy(data[12:16], "VP8X")
		data[16] = byte(len(body))
		copy(data[20:], body)
		return data
	}
	if _, err := ValidateBackgroundImage(makeWebP(8192, 8192)); err == nil {
		t.Fatal("40MP limit not enforced")
	}
	if _, err := ValidateBackgroundImage(makeWebP(8193, 1)); err == nil {
		t.Fatal("side limit not enforced")
	}
	if _, err := ValidateBrandImage(makeWebP(2048, 2048)); err != nil {
		t.Fatalf("valid brand dimensions rejected: %v", err)
	}
	if _, err := ValidateBrandImage(makeWebP(5000, 5000)); err == nil {
		t.Fatal("brand limit not enforced")
	}
}
