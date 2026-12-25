// Package image validates raster image uploads using standard library decoders.
// It bounds read size, inspects headers and pixel counts before allocating
// pixel buffers, and runs a full decode to reject corrupt or disguised files.
package image

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	stdimage "image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
	"golang.org/x/sync/semaphore"
)

const (
	// DefaultMaxBytes is the default maximum image byte size (10 MiB).
	DefaultMaxBytes int64 = 10 << 20
	// DefaultMaxPixels is the default maximum width*height pixel count (25 MP)
	// enforced before decoding full pixel buffers to prevent decompression bombs.
	DefaultMaxPixels int64 = 25_000_000
)

var (
	// ErrTooLarge reports an image whose encoded byte size exceeds Policy.MaxBytes.
	ErrTooLarge = errors.New("image: exceeds maximum byte size")
	// ErrUnsupportedFormat reports an unrecognized or disallowed image format.
	ErrUnsupportedFormat = errors.New("image: unsupported format")
	// ErrDimensions reports image dimensions outside Policy min/max bounds.
	ErrDimensions = errors.New("image: dimensions out of allowed bounds")
	// ErrTooManyPixels reports width*height exceeding Policy.MaxPixels.
	ErrTooManyPixels = errors.New("image: pixel count exceeds limit")
	// ErrCorrupt reports truncated, malformed, or undecodable image data.
	ErrCorrupt = errors.New("image: corrupt or invalid image data")
)

var canonicalMediaTypes = map[string]string{
	"png":  "image/png",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
}

// Policy configures image validation limits. Zero values select safe defaults:
// AllowedFormats defaults to png, jpeg and gif; MaxBytes defaults to
// DefaultMaxBytes; MaxPixels defaults to DefaultMaxPixels.
type Policy struct {
	AllowedFormats []string
	MaxBytes       int64
	MinWidth       int
	MaxWidth       int
	MinHeight      int
	MaxHeight      int
	MaxPixels      int64
}

// Info describes a validated image.
type Info struct {
	Format    string
	MediaType string
	Width     int
	Height    int
	Size      int64
}

type normalizedPolicy struct {
	allowed   map[string]bool
	maxBytes  int64
	minWidth  int
	maxWidth  int
	minHeight int
	maxHeight int
	maxPixels int64
}

func (p Policy) normalize() (normalizedPolicy, error) {
	maxBytes := p.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBytes < 1 || maxBytes == math.MaxInt64 {
		return normalizedPolicy{}, fmt.Errorf("image: invalid MaxBytes %d", p.MaxBytes)
	}
	maxPixels := p.MaxPixels
	if maxPixels == 0 {
		maxPixels = DefaultMaxPixels
	}
	if maxPixels < 1 {
		return normalizedPolicy{}, fmt.Errorf("image: invalid MaxPixels %d", p.MaxPixels)
	}
	if p.MinWidth < 0 || p.MaxWidth < 0 || p.MinHeight < 0 || p.MaxHeight < 0 {
		return normalizedPolicy{}, fmt.Errorf("image: negative dimension bound")
	}
	if p.MaxWidth > 0 && p.MinWidth > p.MaxWidth {
		return normalizedPolicy{}, fmt.Errorf("image: MinWidth %d exceeds MaxWidth %d", p.MinWidth, p.MaxWidth)
	}
	if p.MaxHeight > 0 && p.MinHeight > p.MaxHeight {
		return normalizedPolicy{}, fmt.Errorf("image: MinHeight %d exceeds MaxHeight %d", p.MinHeight, p.MaxHeight)
	}

	formats := p.AllowedFormats
	if len(formats) == 0 {
		formats = []string{"png", "jpeg", "gif"}
	}
	allowed := make(map[string]bool, len(formats))
	for _, raw := range formats {
		f := strings.ToLower(strings.TrimSpace(raw))
		if f == "jpg" {
			f = "jpeg"
		}
		if _, ok := canonicalMediaTypes[f]; !ok {
			return normalizedPolicy{}, fmt.Errorf("image: unsupported policy format %q", raw)
		}
		allowed[f] = true
	}

	return normalizedPolicy{
		allowed:   allowed,
		maxBytes:  maxBytes,
		minWidth:  p.MinWidth,
		maxWidth:  p.MaxWidth,
		minHeight: p.MinHeight,
		maxHeight: p.MaxHeight,
		maxPixels: maxPixels,
	}, nil
}

// Validate reads up to policy.MaxBytes+1 bytes from r and validates the image
// header, pixel count, dimension bounds, format allowlist, and full decoded
// image data without eagerly buffering the entire stream before header checks.
func Validate(r io.Reader, policy Policy) (Info, error) {
	if r == nil {
		return Info{}, fmt.Errorf("image: reader is required")
	}
	np, err := policy.normalize()
	if err != nil {
		return Info{}, err
	}
	return validateReader(r, np)
}

// ValidateBytes validates an in-memory image slice against policy.
func ValidateBytes(data []byte, policy Policy) (Info, error) {
	np, err := policy.normalize()
	if err != nil {
		return Info{}, err
	}
	if int64(len(data)) > np.maxBytes {
		return Info{}, fmt.Errorf("%w: %d exceeds %d bytes", ErrTooLarge, len(data), np.maxBytes)
	}
	return validateNormalized(data, np)
}

// ValidateUpload validates an uploaded file field in batch against policy
// before Batch.Save stores it. If fieldName has no uploaded file in batch,
// ValidateUpload returns a zero Info and a nil error.
func ValidateUpload(batch *upload.Batch, fieldName string, policy Policy) (Info, error) {
	if batch == nil {
		return Info{}, fmt.Errorf("image: upload batch is required")
	}
	if fieldName == "" {
		return Info{}, fmt.Errorf("image: upload field name is required")
	}
	np, err := policy.normalize()
	if err != nil {
		return Info{}, err
	}
	var info Info
	err = batch.ValidateContent(fieldName, func(r io.Reader, _ upload.Stored) error {
		validated, err := validateReader(r, np)
		if err != nil {
			return err
		}
		info = validated
		return nil
	})
	if err != nil {
		return Info{}, err
	}
	return info, nil
}

type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && c.err == nil {
		c.err = err
	}
	return n, err
}

func validateReader(r io.Reader, np normalizedPolicy) (Info, error) {
	// Fast path for seekable readers (*io.SectionReader from upload.Batch,
	// *bytes.Reader, *os.File): inspect header and stream full decode directly
	// without buffering the encoded file in RAM.
	if rs, ok := r.(io.ReadSeeker); ok {
		if cur, err := rs.Seek(0, io.SeekCurrent); err == nil {
			if end, err := rs.Seek(0, io.SeekEnd); err == nil {
				if _, err := rs.Seek(cur, io.SeekStart); err == nil {
					size := end - cur
					if size == 0 {
						return Info{}, fmt.Errorf("%w: empty input", ErrCorrupt)
					}
					if size > np.maxBytes {
						return Info{}, fmt.Errorf("%w: exceeds %d bytes", ErrTooLarge, np.maxBytes)
					}
					cfg, format, err := decodeAndCheckHeader(bufio.NewReaderSize(io.LimitReader(rs, size), 4096), np)
					if err != nil {
						return Info{}, err
					}
					if _, err := rs.Seek(cur, io.SeekStart); err != nil {
						return Info{}, err
					}
					if err := decodePixels(bufio.NewReaderSize(io.LimitReader(rs, size), 4096), cfg, format); err != nil {
						return Info{}, err
					}
					return Info{
						Format:    format,
						MediaType: canonicalMediaTypes[format],
						Width:     cfg.Width,
						Height:    cfg.Height,
						Size:      size,
					}, nil
				}
			}
		}
	}

	// Non-seekable stream: tee only the header bytes read by DecodeConfig so
	// invalid formats, oversized dimensions, and pixel bombs fail fast without
	// reading or buffering the rest of the stream.
	cr := &countingReader{r: io.LimitReader(r, np.maxBytes+1)}
	var headerBuf bytes.Buffer
	cfg, format, err := decodeAndCheckHeader(io.TeeReader(cr, &headerBuf), np)
	if cr.err != nil {
		return Info{}, cr.err
	}
	if cr.n > np.maxBytes {
		return Info{}, fmt.Errorf("%w: exceeds %d bytes", ErrTooLarge, np.maxBytes)
	}
	if err != nil {
		if headerBuf.Len() == 0 {
			return Info{}, fmt.Errorf("%w: empty input", ErrCorrupt)
		}
		return Info{}, err
	}
	stream := io.MultiReader(bytes.NewReader(headerBuf.Bytes()), cr)
	err = decodePixels(bufio.NewReaderSize(stream, 4096), cfg, format)
	if cr.err != nil {
		return Info{}, cr.err
	}
	if cr.n > np.maxBytes {
		return Info{}, fmt.Errorf("%w: exceeds %d bytes", ErrTooLarge, np.maxBytes)
	}
	if err != nil {
		return Info{}, err
	}
	// Drain any remaining bytes up to maxBytes+1 to enforce MaxBytes and report exact Info.Size.
	if _, err := io.Copy(io.Discard, cr); err != nil {
		return Info{}, err
	}
	if cr.n > np.maxBytes {
		return Info{}, fmt.Errorf("%w: exceeds %d bytes", ErrTooLarge, np.maxBytes)
	}
	return Info{
		Format:    format,
		MediaType: canonicalMediaTypes[format],
		Width:     cfg.Width,
		Height:    cfg.Height,
		Size:      cr.n,
	}, nil
}

func decodeAndCheckHeader(r io.Reader, np normalizedPolicy) (stdimage.Config, string, error) {
	cfg, format, err := stdimage.DecodeConfig(r)
	if err != nil {
		if errors.Is(err, stdimage.ErrFormat) {
			return stdimage.Config{}, "", fmt.Errorf("%w: unrecognized image format", ErrUnsupportedFormat)
		}
		return stdimage.Config{}, "", fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if !np.allowed[format] {
		return stdimage.Config{}, "", fmt.Errorf("%w: %q is not allowed", ErrUnsupportedFormat, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return stdimage.Config{}, "", fmt.Errorf("%w: invalid dimensions %dx%d", ErrCorrupt, cfg.Width, cfg.Height)
	}
	// Overflow-safe pixel bound check before allocating any pixel buffer.
	if int64(cfg.Width) > np.maxPixels/int64(cfg.Height) {
		return stdimage.Config{}, "", fmt.Errorf("%w: %dx%d exceeds %d pixels", ErrTooManyPixels, cfg.Width, cfg.Height, np.maxPixels)
	}
	if np.minWidth > 0 && cfg.Width < np.minWidth {
		return stdimage.Config{}, "", fmt.Errorf("%w: width %d below minimum %d", ErrDimensions, cfg.Width, np.minWidth)
	}
	if np.maxWidth > 0 && cfg.Width > np.maxWidth {
		return stdimage.Config{}, "", fmt.Errorf("%w: width %d exceeds maximum %d", ErrDimensions, cfg.Width, np.maxWidth)
	}
	if np.minHeight > 0 && cfg.Height < np.minHeight {
		return stdimage.Config{}, "", fmt.Errorf("%w: height %d below minimum %d", ErrDimensions, cfg.Height, np.minHeight)
	}
	if np.maxHeight > 0 && cfg.Height > np.maxHeight {
		return stdimage.Config{}, "", fmt.Errorf("%w: height %d exceeds maximum %d", ErrDimensions, cfg.Height, np.maxHeight)
	}
	return cfg, format, nil
}

func validateNormalized(data []byte, np normalizedPolicy) (Info, error) {
	if len(data) == 0 {
		return Info{}, fmt.Errorf("%w: empty input", ErrCorrupt)
	}
	cfg, format, err := decodeAndCheckHeader(bytes.NewReader(data), np)
	if err != nil {
		return Info{}, err
	}
	if err := decodePixels(bytes.NewReader(data), cfg, format); err != nil {
		return Info{}, err
	}
	return Info{
		Format:    format,
		MediaType: canonicalMediaTypes[format],
		Width:     cfg.Width,
		Height:    cfg.Height,
		Size:      int64(len(data)),
	}, nil
}

// Share one budget across all validation paths. A policy allowing more than
// the default can still decode a larger image, but only on its own.
var decodeBudget = semaphore.NewWeighted(DefaultMaxPixels)

func decodePixels(r io.Reader, cfg stdimage.Config, format string) error {
	// decodeAndCheckHeader has already checked this product for overflow.
	pixels := min(int64(cfg.Width)*int64(cfg.Height), DefaultMaxPixels)
	if err := decodeBudget.Acquire(context.Background(), pixels); err != nil {
		return err
	}
	defer decodeBudget.Release(pixels)

	img, decodedFormat, err := stdimage.Decode(r)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if decodedFormat != format || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return fmt.Errorf("%w: decoded image disagrees with header", ErrCorrupt)
	}
	return nil
}
