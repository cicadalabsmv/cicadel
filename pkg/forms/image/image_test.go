package image_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	stdimage "image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"mime/multipart"
	"net/http/httptest"
	"sync"
	"testing"

	img "github.com/cicadalabsmv/cicadel/pkg/forms/image"
	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
)

func makeImage(w, h int) *stdimage.RGBA {
	m := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetRGBA(x, y, color.RGBA{R: uint8(x * 7), G: uint8(y * 11), B: 180, A: 255})
		}
	}
	return m
}

func encodePNG(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, makeImage(w, h)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeJPEG(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, makeImage(w, h), &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeGIF(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, makeImage(w, h), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildPNGHeader constructs a PNG with a valid IHDR chunk claiming width x height
// and optional payload bytes after IHDR (no full pixel buffer allocated).
func buildPNGHeader(width, height uint32, trailing []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")

	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type: RGB

	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(ihdr)))
	buf.Write(length[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])

	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr[:])
	var sum [4]byte
	binary.BigEndian.PutUint32(sum[:], crc.Sum32())
	buf.Write(sum[:])

	buf.Write(trailing)
	return buf.Bytes()
}

func TestValidateFormats(t *testing.T) {
	tests := []struct {
		name      string
		data      []byte
		format    string
		mediaType string
		w, h      int
	}{
		{"png", encodePNG(t, 24, 16), "png", "image/png", 24, 16},
		{"jpeg", encodeJPEG(t, 32, 20), "jpeg", "image/jpeg", 32, 20},
		{"gif", encodeGIF(t, 12, 18), "gif", "image/gif", 12, 18},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info, err := img.Validate(bytes.NewReader(tc.data), img.Policy{})
			if err != nil {
				t.Fatalf("Validate failed: %v", err)
			}
			if info.Format != tc.format || info.MediaType != tc.mediaType || info.Width != tc.w || info.Height != tc.h || info.Size != int64(len(tc.data)) {
				t.Fatalf("unexpected info: %+v", info)
			}
			infoBytes, err := img.ValidateBytes(tc.data, img.Policy{})
			if err != nil || infoBytes != info {
				t.Fatalf("ValidateBytes mismatch: %+v %v", infoBytes, err)
			}
		})
	}
}

func TestValidatePixelBombRejectedBeforeDecode(t *testing.T) {
	// A 100,000 x 100,000 PNG would require 40 GB if decoded. DecodeConfig catches it
	// from just the 33-byte IHDR header.
	bomb := buildPNGHeader(100_000, 100_000, nil)
	_, err := img.Validate(bytes.NewReader(bomb), img.Policy{})
	if !errors.Is(err, img.ErrTooManyPixels) {
		t.Fatalf("expected ErrTooManyPixels, got %v", err)
	}

	// Dimensions that overflow PNG's own header limits are also rejected safely before decode.
	overflowBomb := buildPNGHeader(math.MaxInt32, math.MaxInt32, nil)
	_, err = img.ValidateBytes(overflowBomb, img.Policy{})
	if !errors.Is(err, img.ErrCorrupt) && !errors.Is(err, img.ErrTooManyPixels) {
		t.Fatalf("expected ErrCorrupt or ErrTooManyPixels for extreme dimensions, got %v", err)
	}

	// Custom lower MaxPixels limit.
	small := encodePNG(t, 20, 20) // 400 pixels
	if _, err := img.ValidateBytes(small, img.Policy{MaxPixels: 399}); !errors.Is(err, img.ErrTooManyPixels) {
		t.Fatalf("expected ErrTooManyPixels at 399, got %v", err)
	}
	if _, err := img.ValidateBytes(small, img.Policy{MaxPixels: 400}); err != nil {
		t.Fatalf("expected 400 pixels to pass MaxPixels=400, got %v", err)
	}
}

func TestValidateCorruptTruncatedAndDisguised(t *testing.T) {
	validPNG := encodePNG(t, 16, 16)
	validJPEG := encodeJPEG(t, 16, 16)

	t.Run("truncated png", func(t *testing.T) {
		_, err := img.ValidateBytes(validPNG[:len(validPNG)/2], img.Policy{})
		if !errors.Is(err, img.ErrCorrupt) {
			t.Fatalf("expected ErrCorrupt, got %v", err)
		}
	})

	t.Run("truncated jpeg", func(t *testing.T) {
		_, err := img.ValidateBytes(validJPEG[:len(validJPEG)/2], img.Policy{})
		if !errors.Is(err, img.ErrCorrupt) {
			t.Fatalf("expected ErrCorrupt, got %v", err)
		}
	})

	t.Run("fake png header with html body", func(t *testing.T) {
		disguised := buildPNGHeader(10, 10, []byte("<html><script>alert(1)</script></html>"))
		_, err := img.ValidateBytes(disguised, img.Policy{})
		if !errors.Is(err, img.ErrCorrupt) {
			t.Fatalf("expected ErrCorrupt, got %v", err)
		}
	})

	t.Run("plain html disguised as image", func(t *testing.T) {
		_, err := img.ValidateBytes([]byte("<!doctype html><html><body>hi</body></html>"), img.Policy{})
		if !errors.Is(err, img.ErrUnsupportedFormat) {
			t.Fatalf("expected ErrUnsupportedFormat, got %v", err)
		}
	})

	t.Run("svg rejected", func(t *testing.T) {
		_, err := img.ValidateBytes([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), img.Policy{})
		if !errors.Is(err, img.ErrUnsupportedFormat) {
			t.Fatalf("expected ErrUnsupportedFormat, got %v", err)
		}
	})

	t.Run("empty input", func(t *testing.T) {
		_, err := img.ValidateBytes(nil, img.Policy{})
		if !errors.Is(err, img.ErrCorrupt) {
			t.Fatalf("expected ErrCorrupt, got %v", err)
		}
	})
}

func TestValidateBoundsAndAllowlist(t *testing.T) {
	pngData := encodePNG(t, 40, 20)
	gifData := encodeGIF(t, 40, 20)
	jpgData := encodeJPEG(t, 40, 20)

	// Size limit.
	if _, err := img.Validate(bytes.NewReader(pngData), img.Policy{MaxBytes: int64(len(pngData) - 1)}); !errors.Is(err, img.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	if _, err := img.ValidateBytes(pngData, img.Policy{MaxBytes: int64(len(pngData) - 1)}); !errors.Is(err, img.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge from ValidateBytes, got %v", err)
	}
	if _, err := img.Validate(bytes.NewReader(pngData), img.Policy{MaxBytes: int64(len(pngData))}); err != nil {
		t.Fatalf("exact MaxBytes rejected: %v", err)
	}

	// Format allowlist (and jpg alias).
	if _, err := img.ValidateBytes(gifData, img.Policy{AllowedFormats: []string{"png", "jpg"}}); !errors.Is(err, img.ErrUnsupportedFormat) {
		t.Fatalf("expected ErrUnsupportedFormat for disallowed gif, got %v", err)
	}
	if info, err := img.ValidateBytes(jpgData, img.Policy{AllowedFormats: []string{"JPG"}}); err != nil || info.Format != "jpeg" || info.MediaType != "image/jpeg" {
		t.Fatalf("jpg alias failed: %+v %v", info, err)
	}

	// Min/max dimensions.
	for _, tc := range []struct {
		name   string
		policy img.Policy
		ok     bool
	}{
		{"min width fail", img.Policy{MinWidth: 41}, false},
		{"min width pass", img.Policy{MinWidth: 40}, true},
		{"max width fail", img.Policy{MaxWidth: 39}, false},
		{"max width pass", img.Policy{MaxWidth: 40}, true},
		{"min height fail", img.Policy{MinHeight: 21}, false},
		{"min height pass", img.Policy{MinHeight: 20}, true},
		{"max height fail", img.Policy{MaxHeight: 19}, false},
		{"max height pass", img.Policy{MaxHeight: 20}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := img.ValidateBytes(pngData, tc.policy)
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok && !errors.Is(err, img.ErrDimensions) {
				t.Fatalf("expected ErrDimensions, got %v", err)
			}
		})
	}
}

func TestInvalidPolicyAndNilInputs(t *testing.T) {
	badPolicies := []img.Policy{
		{MaxBytes: -1},
		{MaxBytes: math.MaxInt64},
		{MaxPixels: -5},
		{MinWidth: -1},
		{MaxWidth: -1},
		{MinHeight: -1},
		{MaxHeight: -1},
		{MinWidth: 100, MaxWidth: 50},
		{MinHeight: 100, MaxHeight: 50},
		{AllowedFormats: []string{"webp"}},
		{AllowedFormats: []string{""}},
	}
	for _, p := range badPolicies {
		if _, err := img.ValidateBytes([]byte("x"), p); err == nil {
			t.Fatalf("invalid policy accepted: %+v", p)
		}
	}
	if _, err := img.Validate(nil, img.Policy{}); err == nil {
		t.Fatal("nil reader accepted")
	}
	if _, err := img.ValidateUpload(nil, "avatar", img.Policy{}); err == nil {
		t.Fatal("nil batch accepted")
	}
}

func TestValidateUploadIntegration(t *testing.T) {
	parseMultipart := func(t *testing.T, fieldName, filename string, content []byte) *upload.Batch {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		if filename != "" {
			part, err := mw.CreateFormFile(fieldName, filename)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		mw.Close()
		r := httptest.NewRequest("POST", "/upload", &body)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		batch, err := upload.Parse(httptest.NewRecorder(), r, upload.Config{
			MaxBytes: 1 << 20,
			Fields: []upload.Field{{
				Name:       "avatar",
				MaxBytes:   512 << 10,
				MediaTypes: []string{"image/png", "image/jpeg", "image/gif"},
				Extensions: []string{".png", ".jpg", ".gif"},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { batch.Close() })
		return batch
	}

	t.Run("valid uploaded png", func(t *testing.T) {
		pngBytes := encodePNG(t, 64, 48)
		batch := parseMultipart(t, "avatar", "photo.png", pngBytes)
		info, err := img.ValidateUpload(batch, "avatar", img.Policy{MaxWidth: 128, MaxHeight: 128})
		if err != nil {
			t.Fatalf("ValidateUpload failed: %v", err)
		}
		if info.Format != "png" || info.MediaType != "image/png" || info.Width != 64 || info.Height != 48 || info.Size != int64(len(pngBytes)) {
			t.Fatalf("unexpected info: %+v", info)
		}
	})

	t.Run("optional missing upload returns zero info and nil error", func(t *testing.T) {
		batch := parseMultipart(t, "avatar", "", nil)
		info, err := img.ValidateUpload(batch, "avatar", img.Policy{})
		if err != nil || info != (img.Info{}) {
			t.Fatalf("expected zero info and nil err, got %+v %v", info, err)
		}
	})

	t.Run("pixel bomb upload rejected", func(t *testing.T) {
		bomb := buildPNGHeader(50_000, 50_000, nil)
		batch := parseMultipart(t, "avatar", "bomb.png", bomb)
		_, err := img.ValidateUpload(batch, "avatar", img.Policy{})
		if !errors.Is(err, img.ErrTooManyPixels) {
			t.Fatalf("expected ErrTooManyPixels, got %v", err)
		}
	})

	t.Run("empty field name rejected", func(t *testing.T) {
		batch := parseMultipart(t, "avatar", "", nil)
		if _, err := img.ValidateUpload(batch, "", img.Policy{}); err == nil {
			t.Fatal("empty field name accepted")
		}
	})
}

func TestValidateConcurrentRace(t *testing.T) {
	pngData := encodePNG(t, 30, 20)
	jpgData := encodeJPEG(t, 20, 30)
	bomb := buildPNGHeader(10_000, 10_000, nil)
	policy := img.Policy{MaxBytes: 1 << 20, MaxPixels: 100_000}

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			switch i % 3 {
			case 0:
				info, err := img.Validate(bytes.NewReader(pngData), policy)
				if err != nil || info.Format != "png" {
					t.Errorf("png failed: %+v %v", info, err)
				}
			case 1:
				info, err := img.ValidateBytes(jpgData, policy)
				if err != nil || info.Format != "jpeg" {
					t.Errorf("jpeg failed: %+v %v", info, err)
				}
			case 2:
				if _, err := img.Validate(bytes.NewReader(bomb), policy); !errors.Is(err, img.ErrTooManyPixels) {
					t.Errorf("bomb error: %v", err)
				}
			}
		})
	}
	wg.Wait()
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestValidateReaderError(t *testing.T) {
	if _, err := img.Validate(failingReader{}, img.Policy{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected reader error, got %v", err)
	}
}

func FuzzValidate(f *testing.F) {
	f.Add(encodePNG(f, 4, 4))
	f.Add(encodeJPEG(f, 4, 4))
	f.Add(encodeGIF(f, 4, 4))
	f.Add(buildPNGHeader(100_000, 100_000, nil))
	f.Add(buildPNGHeader(4, 4, []byte("<html>")))
	f.Add([]byte("<html>not an image</html>"))
	f.Add([]byte{})

	policy := img.Policy{
		MaxBytes:  64 * 1024,
		MaxPixels: 64 * 1024,
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		info, err := img.ValidateBytes(data, policy)
		if err != nil {
			return
		}
		if info.Width <= 0 || info.Height <= 0 {
			t.Fatalf("non-positive dimensions accepted: %+v", info)
		}
		if int64(info.Width)*int64(info.Height) > policy.MaxPixels {
			t.Fatalf("pixel limit bypassed: %+v", info)
		}
		if info.Size != int64(len(data)) || info.Size > policy.MaxBytes {
			t.Fatalf("size mismatch: %+v len=%d", info, len(data))
		}
		if info.MediaType != "image/png" && info.MediaType != "image/jpeg" && info.MediaType != "image/gif" {
			t.Fatalf("unexpected media type: %+v", info)
		}
	})
}
