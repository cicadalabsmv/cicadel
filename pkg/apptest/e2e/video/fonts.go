package video

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

type fontRole int

const (
	fontRoleRegular fontRole = iota
	fontRoleMedium
	fontRoleBold
	fontRoleSystemUI
)

type cachedFace struct {
	mu   sync.Mutex
	face font.Face
}

type faceCacheKey struct {
	fontPath string
	fileMod  int64
	fileSize int64
	role     fontRole
	sizeQ    int // quantized to 0.25px increments
}

type customFontCacheKey struct {
	path     string
	fileMod  int64
	fileSize int64
}

var (
	bundledFontsOnce sync.Once
	bundledRegular   *opentype.Font
	bundledMedium    *opentype.Font
	bundledBold      *opentype.Font

	systemUIFontOnce sync.Once
	systemUIFont     *opentype.Font

	customFontMu    sync.RWMutex
	customFontCache = map[customFontCacheKey]*opentype.Font{}

	faceCacheMu sync.RWMutex
	faceCache   = map[faceCacheKey]*cachedFace{}
)

func initBundledFonts() {
	bundledFontsOnce.Do(func() {
		var err error
		bundledRegular, err = opentype.Parse(goregular.TTF)
		if err != nil {
			panic(fmt.Sprintf("video: parse bundled goregular font: %v", err))
		}
		bundledMedium, err = opentype.Parse(gomedium.TTF)
		if err != nil {
			bundledMedium = bundledRegular
		}
		bundledBold, err = opentype.Parse(gobold.TTF)
		if err != nil {
			bundledBold = bundledRegular
		}
	})
}

func getBundledFont(role fontRole) *opentype.Font {
	initBundledFonts()
	switch role {
	case fontRoleBold:
		return bundledBold
	case fontRoleMedium:
		return bundledMedium
	default:
		return bundledRegular
	}
}

func systemUIFontCandidates() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"/System/Library/Fonts/HelveticaNeue.ttc",
			"/System/Library/Fonts/Supplemental/Arial.ttf",
			"/System/Library/Fonts/Helvetica.ttc",
		}
	case "windows":
		return []string{
			`C:\Windows\Fonts\segoeui.ttf`,
			`C:\Windows\Fonts\arial.ttf`,
		}
	default:
		return []string{
			"/usr/share/fonts/truetype/inter/Inter-Regular.ttf",
			"/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf",
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
			"/usr/share/fonts/TTF/DejaVuSans.ttf",
		}
	}
}

func getSystemUIFont() *opentype.Font {
	systemUIFontOnce.Do(func() {
		for _, candidate := range systemUIFontCandidates() {
			f, err := parseFontFile(candidate, true)
			if err == nil && f != nil {
				systemUIFont = f
				return
			}
		}
		systemUIFont = getBundledFont(fontRoleRegular)
	})
	return systemUIFont
}

func parseFontFile(path string, preferRegularInCollection bool) (*opentype.Font, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read font %q: %w", path, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("font file %q is empty", path)
	}
	f, parseErr := opentype.Parse(data)
	if parseErr == nil {
		return f, nil
	}
	col, colErr := opentype.ParseCollection(data)
	if colErr != nil {
		return nil, fmt.Errorf("parse TrueType/OpenType font %q: %w", path, parseErr)
	}
	num := col.NumFonts()
	if num <= 0 {
		return nil, fmt.Errorf("font collection %q contains no faces", path)
	}
	if preferRegularInCollection {
		var buf sfnt.Buffer
		for i := 0; i < num; i++ {
			cand, err := col.Font(i)
			if err != nil {
				continue
			}
			sub, err := cand.Name(&buf, sfnt.NameIDSubfamily)
			if err == nil {
				norm := strings.ToLower(strings.TrimSpace(sub))
				if norm == "regular" || norm == "normal" {
					return cand, nil
				}
			}
		}
	}
	f0, err := col.Font(0)
	if err != nil {
		return nil, fmt.Errorf("load face 0 from font collection %q: %w", path, err)
	}
	return f0, nil
}

// ValidateFontPath verifies that path points to a readable, valid TrueType,
// OpenType, or TrueType Collection (.ttf, .otf, .ttc) font file. An empty path
// is valid and selects the built-in proportional fonts.
func ValidateFontPath(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	_, _, _, err := loadCustomFont(trimmed)
	return err
}

func loadCustomFont(path string) (*opentype.Font, int64, int64, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, 0, 0, nil
	}
	absPath := trimmed
	if p, err := filepath.Abs(trimmed); err == nil {
		absPath = p
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("video: font file %q unavailable: %w", path, err)
	}
	if info.IsDir() {
		return nil, 0, 0, fmt.Errorf("video: font path %q is a directory", path)
	}
	key := customFontCacheKey{
		path:     absPath,
		fileMod:  info.ModTime().UnixNano(),
		fileSize: info.Size(),
	}

	customFontMu.RLock()
	if cached, ok := customFontCache[key]; ok {
		customFontMu.RUnlock()
		return cached, key.fileMod, key.fileSize, nil
	}
	customFontMu.RUnlock()

	parsed, err := parseFontFile(absPath, false)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("video: %w", err)
	}

	customFontMu.Lock()
	customFontCache[key] = parsed
	customFontMu.Unlock()
	return parsed, key.fileMod, key.fileSize, nil
}

func getCachedFace(fontPath string, role fontRole, sizePx float64) (*cachedFace, error) {
	if sizePx < 6 {
		sizePx = 6
	}
	if sizePx > 144 {
		sizePx = 144
	}
	sizeQ := int(math.Round(sizePx * 4))
	effectiveSize := float64(sizeQ) / 4.0

	trimmedPath := strings.TrimSpace(fontPath)
	var (
		parsedFont *opentype.Font
		fileMod    int64
		fileSize   int64
		cachePath  string
	)
	if trimmedPath != "" {
		var err error
		parsedFont, fileMod, fileSize, err = loadCustomFont(trimmedPath)
		if err != nil {
			return nil, err
		}
		if p, absErr := filepath.Abs(trimmedPath); absErr == nil {
			cachePath = p
		} else {
			cachePath = trimmedPath
		}
	}

	key := faceCacheKey{
		fontPath: cachePath,
		fileMod:  fileMod,
		fileSize: fileSize,
		role:     role,
		sizeQ:    sizeQ,
	}

	faceCacheMu.RLock()
	if cf, ok := faceCache[key]; ok {
		faceCacheMu.RUnlock()
		return cf, nil
	}
	faceCacheMu.RUnlock()

	if parsedFont == nil {
		if role == fontRoleSystemUI {
			parsedFont = getSystemUIFont()
		} else {
			parsedFont = getBundledFont(role)
		}
	}

	face, err := opentype.NewFace(parsedFont, &opentype.FaceOptions{
		Size:    effectiveSize,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil, fmt.Errorf("video: create font face (%s %.2fpx): %w", trimmedPath, effectiveSize, err)
	}

	cf := &cachedFace{face: face}
	faceCacheMu.Lock()
	if existing, ok := faceCache[key]; ok {
		faceCacheMu.Unlock()
		_ = face.Close()
		return existing, nil
	}
	faceCache[key] = cf
	faceCacheMu.Unlock()
	return cf, nil
}

// mustGetFace returns the requested cachedFace, falling back to the bundled
// proportional font only if a custom font fails unexpectedly at render time.
func mustGetFace(fontPath string, role fontRole, sizePx float64) *cachedFace {
	cf, err := getCachedFace(fontPath, role, sizePx)
	if err == nil {
		return cf
	}
	fallback, _ := getCachedFace("", role, sizePx)
	return fallback
}

func (cf *cachedFace) metrics() font.Metrics {
	cf.mu.Lock()
	defer cf.mu.Unlock()
	return cf.face.Metrics()
}

func (cf *cachedFace) measurePx(s string) int {
	if s == "" {
		return 0
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	return font.MeasureString(cf.face, s).Ceil()
}

// drawBaseline renders s onto dst with the text origin at (x, baselineY).
func (cf *cachedFace) drawBaseline(dst *image.RGBA, x int, baselineY fixed.Int26_6, s string, c color.RGBA) {
	if dst == nil || s == "" || c.A == 0 {
		return
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}),
		Face: cf.face,
		Dot: fixed.Point26_6{
			X: fixed.I(x),
			Y: baselineY,
		},
	}
	d.DrawString(s)
}

// drawCenteredInBox renders single-line s optically vertically centered inside
// the vertical band [boxY, boxY+boxH) starting horizontally at x.
func (cf *cachedFace) drawCenteredInBox(dst *image.RGBA, x, boxY, boxH int, s string, c color.RGBA) {
	if dst == nil || s == "" || c.A == 0 {
		return
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	baseline := centeredBaselineY(boxY, boxH, cf.face.Metrics())
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}),
		Face: cf.face,
		Dot: fixed.Point26_6{
			X: fixed.I(x),
			Y: baseline,
		},
	}
	d.DrawString(s)
}

// drawCenteredXY renders single-line s both horizontally and vertically
// centered within the rectangle (boxX, boxY, boxW, boxH).
func (cf *cachedFace) drawCenteredXY(dst *image.RGBA, boxX, boxY, boxW, boxH int, s string, c color.RGBA) {
	if dst == nil || s == "" || c.A == 0 {
		return
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	adv := font.MeasureString(cf.face, s)
	x := fixed.I(boxX) + (fixed.I(boxW)-adv)/2
	baseline := centeredBaselineY(boxY, boxH, cf.face.Metrics())
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}),
		Face: cf.face,
		Dot: fixed.Point26_6{
			X: x,
			Y: baseline,
		},
	}
	d.DrawString(s)
}

func centeredBaselineY(boxY, boxH int, m font.Metrics) fixed.Int26_6 {
	capH := m.CapHeight
	if capH <= 0 {
		capH = m.Ascent * 72 / 100
	}
	return fixed.I(boxY) + (fixed.I(boxH)+capH)/2
}

func (cf *cachedFace) truncate(s string, maxWidthPx int) string {
	if s == "" || maxWidthPx <= 0 {
		return ""
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()
	return truncateLocked(cf.face, s, fixed.I(maxWidthPx))
}

func truncateLocked(face font.Face, s string, maxW fixed.Int26_6) string {
	if font.MeasureString(face, s) <= maxW {
		return s
	}
	const ellipsis = "\u2026"
	ellW := font.MeasureString(face, ellipsis)
	if ellW >= maxW {
		return ellipsis
	}
	runes := []rune(s)
	// Binary search longest prefix that fits with ellipsis.
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := strings.TrimRight(string(runes[:mid]), " \t") + ellipsis
		if font.MeasureString(face, cand) <= maxW {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return ellipsis
	}
	return strings.TrimRight(string(runes[:lo]), " \t") + ellipsis
}

func (cf *cachedFace) wrap(s string, maxWidthPx int) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if maxWidthPx < 24 {
		maxWidthPx = 24
	}
	cf.mu.Lock()
	defer cf.mu.Unlock()

	maxW := fixed.I(maxWidthPx)
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := ""
		for _, w := range words {
			if cur == "" {
				if font.MeasureString(cf.face, w) <= maxW {
					cur = w
				} else {
					parts := breakLongWordLocked(cf.face, w, maxW)
					if len(parts) > 1 {
						lines = append(lines, parts[:len(parts)-1]...)
					}
					cur = parts[len(parts)-1]
				}
				continue
			}
			cand := cur + " " + w
			if font.MeasureString(cf.face, cand) <= maxW {
				cur = cand
			} else {
				lines = append(lines, cur)
				if font.MeasureString(cf.face, w) <= maxW {
					cur = w
				} else {
					parts := breakLongWordLocked(cf.face, w, maxW)
					if len(parts) > 1 {
						lines = append(lines, parts[:len(parts)-1]...)
					}
					cur = parts[len(parts)-1]
				}
			}
		}
		if cur != "" {
			lines = append(lines, cur)
		}
	}
	return lines
}

func breakLongWordLocked(face font.Face, word string, maxW fixed.Int26_6) []string {
	runes := []rune(word)
	var parts []string
	for len(runes) > 0 {
		lo, hi := 1, len(runes)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if font.MeasureString(face, string(runes[:mid])) <= maxW {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		parts = append(parts, string(runes[:lo]))
		runes = runes[lo:]
	}
	return parts
}
