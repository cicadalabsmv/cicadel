package video

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Supported Theme.Preset values.
const (
	ThemePresetSlate    = "slate"
	ThemePresetLight    = "light"
	ThemePresetMidnight = "midnight"
	ThemePresetSunset   = "sunset"
	ThemePresetEmerald  = "emerald"
)

// Supported Theme.FrameStyle values.
const (
	FrameStyleAuto    = "auto"
	FrameStyleMacOS   = "macos"
	FrameStyleMinimal = "minimal"
	FrameStyleBrowser = "browser"
	FrameStyleIPhone  = "iphone"
	FrameStylePixel   = "pixel"
)

const (
	defaultBrandName  = "Cicadel Workflow E2E"
	minCursorScale    = 0.5
	maxCursorScale    = 2.0
	defaultCursorSize = 1.0
)

// Theme configures brand and marketing styling for recorded E2E videos,
// including backdrop gradients, accent colors, browser frame chrome, custom
// TrueType/OpenType fonts, brand labels, and cursor sizing.
type Theme struct {
	Preset        string  `json:"preset,omitempty"`
	Accent        string  `json:"accent,omitempty"`
	BackdropStart string  `json:"backdrop_start,omitempty"`
	BackdropEnd   string  `json:"backdrop_end,omitempty"`
	FrameStyle    string  `json:"frame_style,omitempty"`
	BrandName     string  `json:"brand_name,omitempty"`
	BrandURL      string  `json:"brand_url,omitempty"`
	HideFooter    bool    `json:"hide_footer,omitempty"`
	FontPath      string  `json:"font_path,omitempty"`
	CursorScale   float64 `json:"cursor_scale,omitempty"`
}

// ResolvedTheme holds fully normalized palette tokens and display settings
// derived from a Theme and workflow role.
type ResolvedTheme struct {
	Preset           string
	Dark             bool
	FrameStyle       string
	Accent           color.RGBA
	AccentSecondary  color.RGBA
	BackdropStart    color.RGBA
	BackdropEnd      color.RGBA
	FadeColorHex     string
	PadColorHex      string
	ChromeBg         color.RGBA
	ChromeSurface    color.RGBA
	ChromeBorder     color.RGBA
	ChromeDivider    color.RGBA
	URLPillBg        color.RGBA
	URLPillBorder    color.RGBA
	URLPillText      color.RGBA
	BarBg            color.RGBA
	RolePillBg       color.RGBA
	RolePillText     color.RGBA
	StepPillBg       color.RGBA
	StepPillBorder   color.RGBA
	StepPillText     color.RGBA
	MinimalPillBg    color.RGBA
	MinimalPillEdge  color.RGBA
	MinimalPillText  color.RGBA
	TextPrimary      color.RGBA
	TextSecondary    color.RGBA
	TextMuted        color.RGBA
	FooterRule       color.RGBA
	ShadowColor      color.RGBA
	ShadowAlphaScale float64
	BrandName        string
	BrandURL         string
	HideFooter       bool
	FontPath         string
	CursorScale      float64
}

// ParseThemePreset validates and normalizes a theme preset name. An empty
// string defaults to ThemePresetSlate ("slate").
func ParseThemePreset(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ThemePresetSlate:
		return ThemePresetSlate, nil
	case ThemePresetLight:
		return ThemePresetLight, nil
	case ThemePresetMidnight:
		return ThemePresetMidnight, nil
	case ThemePresetSunset:
		return ThemePresetSunset, nil
	case ThemePresetEmerald:
		return ThemePresetEmerald, nil
	default:
		return "", fmt.Errorf("video: invalid theme preset %q: expected slate, light, midnight, sunset, or emerald", raw)
	}
}

// ParseFrameStyle validates and normalizes a showcase frame style. An empty
// string defaults to FrameStyleAuto ("auto").
func ParseFrameStyle(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", FrameStyleAuto:
		return FrameStyleAuto, nil
	case FrameStyleMacOS:
		return FrameStyleMacOS, nil
	case FrameStyleMinimal:
		return FrameStyleMinimal, nil
	case FrameStyleBrowser:
		return FrameStyleBrowser, nil
	case FrameStyleIPhone:
		return FrameStyleIPhone, nil
	case FrameStylePixel:
		return FrameStylePixel, nil
	default:
		return "", fmt.Errorf("video: invalid frame style %q: expected auto, macos, minimal, browser, iphone, or pixel", raw)
	}
}

// ResolveFrameStyle resolves a Theme.FrameStyle against a viewport name and
// dimensions. When style is empty or "auto", it selects "pixel" for the pixel
// viewport, "iphone" for iphone/mobile or portrait phone dimensions
// (vpW <= 480 && vpH > vpW), and "macos" otherwise.
func ResolveFrameStyle(style, viewportName string, vpW, vpH int) string {
	parsed, err := ParseFrameStyle(style)
	if err != nil {
		parsed = FrameStyleAuto
	}
	if parsed != FrameStyleAuto {
		return parsed
	}
	vp := strings.ToLower(strings.TrimSpace(viewportName))
	if vp == "pixel" {
		return FrameStylePixel
	}
	if vp == "iphone" || vp == "mobile" || (vpW > 0 && vpW <= 480 && vpH > vpW) {
		return FrameStyleIPhone
	}
	return FrameStyleMacOS
}

func isPhoneFrameStyle(style string) bool {
	return style == FrameStyleIPhone || style == FrameStylePixel
}

// ParseHexColor parses a 6-digit hexadecimal RGB color string ("#RRGGBB" or
// "RRGGBB") into an opaque color.RGBA.
func ParseHexColor(raw string) (color.RGBA, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "#")
	if len(s) != 6 {
		return color.RGBA{}, fmt.Errorf("video: invalid hex color %q: expected #RRGGBB", raw)
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return color.RGBA{}, fmt.Errorf("video: invalid hex color %q: expected #RRGGBB", raw)
	}
	return color.RGBA{
		R: uint8((v >> 16) & 0xff),
		G: uint8((v >> 8) & 0xff),
		B: uint8(v & 0xff),
		A: 255,
	}, nil
}

// FormatHexColor encodes c as lowercase "#rrggbb".
func FormatHexColor(c color.RGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// ParseBackdropColors parses a "--bg" specification ("HEX" or "HEX1,HEX2")
// into normalized start and end hex strings.
func ParseBackdropColors(raw string) (startHex, endHex string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	parts := strings.Split(trimmed, ",")
	if len(parts) > 2 {
		return "", "", fmt.Errorf("video: invalid backdrop %q: expected HEX or HEX1,HEX2", raw)
	}
	c1, err := ParseHexColor(parts[0])
	if err != nil {
		return "", "", fmt.Errorf("video: invalid backdrop start color: %w", err)
	}
	startHex = FormatHexColor(c1)
	if len(parts) == 1 {
		return startHex, startHex, nil
	}
	c2, err := ParseHexColor(parts[1])
	if err != nil {
		return "", "", fmt.Errorf("video: invalid backdrop end color: %w", err)
	}
	return startHex, FormatHexColor(c2), nil
}

// ValidateTheme checks all populated fields on t, including preset, frame
// style, hex colors, cursor scale bounds (0.5..2.0), and optional font file.
func ValidateTheme(t Theme) error {
	if strings.TrimSpace(t.Preset) != "" {
		if _, err := ParseThemePreset(t.Preset); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.FrameStyle) != "" {
		if _, err := ParseFrameStyle(t.FrameStyle); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.Accent) != "" {
		if _, err := ParseHexColor(t.Accent); err != nil {
			return fmt.Errorf("accent color: %w", err)
		}
	}
	if strings.TrimSpace(t.BackdropStart) != "" {
		if _, err := ParseHexColor(t.BackdropStart); err != nil {
			return fmt.Errorf("backdrop_start color: %w", err)
		}
	}
	if strings.TrimSpace(t.BackdropEnd) != "" {
		if _, err := ParseHexColor(t.BackdropEnd); err != nil {
			return fmt.Errorf("backdrop_end color: %w", err)
		}
	}
	if t.CursorScale != 0 && (t.CursorScale < minCursorScale || t.CursorScale > maxCursorScale) {
		return fmt.Errorf("video: invalid cursor_scale %g: must be between %.1f and %.1f", t.CursorScale, minCursorScale, maxCursorScale)
	}
	if strings.TrimSpace(t.FontPath) != "" {
		if err := ValidateFontPath(t.FontPath); err != nil {
			return err
		}
	}
	return nil
}

// LoadThemeFile reads, parses, and validates a JSON theme file. Relative
// font_path entries are resolved relative to the theme file directory when not
// found relative to the current working directory.
func LoadThemeFile(path string) (Theme, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Theme{}, fmt.Errorf("video: theme file path is empty")
	}
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return Theme{}, fmt.Errorf("video: read theme file %q: %w", path, err)
	}
	var t Theme
	if err := json.Unmarshal(data, &t); err != nil {
		return Theme{}, fmt.Errorf("video: parse theme file %q: %w", path, err)
	}
	if fp := strings.TrimSpace(t.FontPath); fp != "" && !filepath.IsAbs(fp) {
		if _, statErr := os.Stat(fp); statErr != nil {
			relCandidate := filepath.Join(filepath.Dir(trimmed), fp)
			if _, relErr := os.Stat(relCandidate); relErr == nil {
				t.FontPath = relCandidate
			}
		}
	}
	if err := ValidateTheme(t); err != nil {
		return Theme{}, fmt.Errorf("video: invalid theme file %q: %w", path, err)
	}
	return t, nil
}

// MergeTheme overlays non-zero fields from override onto base.
func MergeTheme(base, override Theme) Theme {
	out := base
	if strings.TrimSpace(override.Preset) != "" {
		out.Preset = strings.TrimSpace(override.Preset)
	}
	if strings.TrimSpace(override.Accent) != "" {
		out.Accent = strings.TrimSpace(override.Accent)
	}
	if strings.TrimSpace(override.BackdropStart) != "" {
		out.BackdropStart = strings.TrimSpace(override.BackdropStart)
	}
	if strings.TrimSpace(override.BackdropEnd) != "" {
		out.BackdropEnd = strings.TrimSpace(override.BackdropEnd)
	}
	if strings.TrimSpace(override.FrameStyle) != "" {
		out.FrameStyle = strings.TrimSpace(override.FrameStyle)
	}
	if strings.TrimSpace(override.BrandName) != "" {
		out.BrandName = strings.TrimSpace(override.BrandName)
	}
	if strings.TrimSpace(override.BrandURL) != "" {
		out.BrandURL = strings.TrimSpace(override.BrandURL)
	}
	if override.HideFooter {
		out.HideFooter = true
	}
	if strings.TrimSpace(override.FontPath) != "" {
		out.FontPath = strings.TrimSpace(override.FontPath)
	}
	if override.CursorScale > 0 {
		out.CursorScale = override.CursorScale
	}
	return out
}

// ResolveTheme turns a Theme and workflow role into concrete rendering tokens.
// Invalid optional overrides gracefully fall back to the selected preset.
func ResolveTheme(t Theme, role string) ResolvedTheme {
	preset, err := ParseThemePreset(t.Preset)
	if err != nil {
		preset = ThemePresetSlate
	}
	frameStyle, err := ParseFrameStyle(t.FrameStyle)
	if err != nil {
		frameStyle = FrameStyleAuto
	}

	var rt ResolvedTheme
	rt.Preset = preset
	rt.FrameStyle = frameStyle

	switch preset {
	case ThemePresetLight:
		rt.Dark = false
		rt.Accent = roleAccentColor(role)
		rt.AccentSecondary = color.RGBA{R: 56, G: 189, B: 248, A: 255}
		rt.BackdropStart = color.RGBA{R: 241, G: 245, B: 249, A: 255} // #f1f5f9
		rt.BackdropEnd = color.RGBA{R: 226, G: 232, B: 240, A: 255}   // #e2e8f0
		rt.ChromeBg = color.RGBA{R: 248, G: 250, B: 252, A: 255}      // #f8fafc
		rt.ChromeSurface = color.RGBA{R: 255, G: 255, B: 255, A: 255} // #ffffff
		rt.ChromeBorder = color.RGBA{R: 203, G: 213, B: 225, A: 220}  // #cbd5e1
		rt.ChromeDivider = color.RGBA{R: 226, G: 232, B: 240, A: 255} // #e2e8f0
		rt.URLPillBg = color.RGBA{R: 241, G: 245, B: 249, A: 240}
		rt.URLPillBorder = color.RGBA{R: 203, G: 213, B: 225, A: 200}
		rt.URLPillText = color.RGBA{R: 71, G: 85, B: 105, A: 255}
		rt.BarBg = color.RGBA{R: 248, G: 250, B: 252, A: 236}
		rt.MinimalPillBg = color.RGBA{R: 255, G: 255, B: 255, A: 236}
		rt.MinimalPillEdge = color.RGBA{R: 203, G: 213, B: 225, A: 210}
		rt.MinimalPillText = color.RGBA{R: 15, G: 23, B: 42, A: 255}
		rt.TextPrimary = color.RGBA{R: 15, G: 23, B: 42, A: 255}
		rt.TextSecondary = color.RGBA{R: 51, G: 65, B: 85, A: 255}
		rt.TextMuted = color.RGBA{R: 100, G: 116, B: 139, A: 255}
		rt.FooterRule = color.RGBA{R: 203, G: 213, B: 225, A: 220}
		rt.ShadowColor = color.RGBA{R: 15, G: 23, B: 42, A: 255}
		rt.ShadowAlphaScale = 0.42

	case ThemePresetMidnight:
		rt.Dark = true
		rt.Accent = color.RGBA{R: 129, G: 140, B: 248, A: 255}          // #818cf8
		rt.AccentSecondary = color.RGBA{R: 56, G: 189, B: 248, A: 255}  // #38bdf8
		rt.BackdropStart = color.RGBA{R: 5, G: 7, B: 20, A: 255}        // #050714
		rt.BackdropEnd = color.RGBA{R: 19, G: 22, B: 51, A: 255}        // #131633
		rt.ChromeBg = color.RGBA{R: 17, G: 21, B: 46, A: 255}           // #11152e
		rt.ChromeSurface = color.RGBA{R: 10, G: 13, B: 30, A: 255}      // #0a0d1e
		rt.ChromeBorder = color.RGBA{R: 55, G: 65, B: 115, A: 195}      // #374173
		rt.ChromeDivider = color.RGBA{R: 38, G: 46, B: 86, A: 235}      // #262e56
		rt.URLPillBg = color.RGBA{R: 9, G: 12, B: 28, A: 230}
		rt.URLPillBorder = color.RGBA{R: 67, G: 76, B: 128, A: 160}
		rt.URLPillText = color.RGBA{R: 199, G: 210, B: 254, A: 255}
		rt.BarBg = color.RGBA{R: 8, G: 11, B: 26, A: 232}
		rt.MinimalPillBg = color.RGBA{R: 10, G: 14, B: 34, A: 228}
		rt.MinimalPillEdge = color.RGBA{R: 129, G: 140, B: 248, A: 110}
		rt.MinimalPillText = color.RGBA{R: 248, G: 250, B: 252, A: 255}
		rt.TextPrimary = color.RGBA{R: 248, G: 250, B: 252, A: 255}
		rt.TextSecondary = color.RGBA{R: 199, G: 210, B: 254, A: 255}
		rt.TextMuted = color.RGBA{R: 148, G: 163, B: 184, A: 255}
		rt.FooterRule = color.RGBA{R: 49, G: 58, B: 102, A: 190}
		rt.ShadowColor = color.RGBA{R: 2, G: 4, B: 16, A: 255}
		rt.ShadowAlphaScale = 1.0

	case ThemePresetSunset:
		rt.Dark = true
		rt.Accent = color.RGBA{R: 249, G: 115, B: 22, A: 255}           // #f97316
		rt.AccentSecondary = color.RGBA{R: 244, G: 63, B: 94, A: 255}   // #f43f5e
		rt.BackdropStart = color.RGBA{R: 28, G: 16, B: 38, A: 255}      // #1c1026
		rt.BackdropEnd = color.RGBA{R: 64, G: 24, B: 46, A: 255}        // #40182e
		rt.ChromeBg = color.RGBA{R: 46, G: 24, B: 44, A: 255}           // #2e182c
		rt.ChromeSurface = color.RGBA{R: 24, G: 13, B: 30, A: 255}      // #180d1e
		rt.ChromeBorder = color.RGBA{R: 115, G: 64, B: 96, A: 185}      // #734060
		rt.ChromeDivider = color.RGBA{R: 88, G: 44, B: 74, A: 230}      // #582c4a
		rt.URLPillBg = color.RGBA{R: 26, G: 14, B: 32, A: 228}
		rt.URLPillBorder = color.RGBA{R: 138, G: 76, B: 106, A: 155}
		rt.URLPillText = color.RGBA{R: 254, G: 215, B: 170, A: 255}
		rt.BarBg = color.RGBA{R: 24, G: 13, B: 32, A: 230}
		rt.MinimalPillBg = color.RGBA{R: 32, G: 16, B: 38, A: 228}
		rt.MinimalPillEdge = color.RGBA{R: 251, G: 146, B: 60, A: 115}
		rt.MinimalPillText = color.RGBA{R: 255, G: 247, B: 237, A: 255}
		rt.TextPrimary = color.RGBA{R: 255, G: 247, B: 237, A: 255}
		rt.TextSecondary = color.RGBA{R: 253, G: 224, B: 196, A: 255}
		rt.TextMuted = color.RGBA{R: 214, G: 172, B: 184, A: 255}
		rt.FooterRule = color.RGBA{R: 102, G: 54, B: 82, A: 190}
		rt.ShadowColor = color.RGBA{R: 12, G: 4, B: 18, A: 255}
		rt.ShadowAlphaScale = 1.0

	case ThemePresetEmerald:
		rt.Dark = true
		rt.Accent = color.RGBA{R: 16, G: 185, B: 129, A: 255}           // #10b981
		rt.AccentSecondary = color.RGBA{R: 45, G: 212, B: 191, A: 255}  // #2dd4bf
		rt.BackdropStart = color.RGBA{R: 6, G: 26, B: 23, A: 255}       // #061a17
		rt.BackdropEnd = color.RGBA{R: 13, G: 47, B: 40, A: 255}        // #0d2f28
		rt.ChromeBg = color.RGBA{R: 15, G: 42, B: 37, A: 255}           // #0f2a25
		rt.ChromeSurface = color.RGBA{R: 8, G: 24, B: 21, A: 255}       // #081815
		rt.ChromeBorder = color.RGBA{R: 45, G: 102, B: 90, A: 185}      // #2d665a
		rt.ChromeDivider = color.RGBA{R: 29, G: 74, B: 65, A: 230}      // #1d4a41
		rt.URLPillBg = color.RGBA{R: 8, G: 26, B: 23, A: 228}
		rt.URLPillBorder = color.RGBA{R: 52, G: 118, B: 104, A: 155}
		rt.URLPillText = color.RGBA{R: 167, G: 243, B: 208, A: 255}
		rt.BarBg = color.RGBA{R: 7, G: 24, B: 21, A: 230}
		rt.MinimalPillBg = color.RGBA{R: 9, G: 30, B: 26, A: 228}
		rt.MinimalPillEdge = color.RGBA{R: 52, G: 211, B: 153, A: 110}
		rt.MinimalPillText = color.RGBA{R: 236, G: 253, B: 245, A: 255}
		rt.TextPrimary = color.RGBA{R: 236, G: 253, B: 245, A: 255}
		rt.TextSecondary = color.RGBA{R: 187, G: 247, B: 208, A: 255}
		rt.TextMuted = color.RGBA{R: 134, G: 184, B: 170, A: 255}
		rt.FooterRule = color.RGBA{R: 35, G: 84, B: 74, A: 190}
		rt.ShadowColor = color.RGBA{R: 2, G: 12, B: 10, A: 255}
		rt.ShadowAlphaScale = 1.0

	default: // ThemePresetSlate
		rt.Dark = true
		rt.Accent = roleAccentColor(role)
		rt.AccentSecondary = color.RGBA{R: 129, G: 140, B: 248, A: 255}
		rt.BackdropStart = color.RGBA{R: 11, G: 17, B: 32, A: 255} // #0b1120
		rt.BackdropEnd = color.RGBA{R: 24, G: 35, B: 56, A: 255}   // #182338
		rt.ChromeBg = color.RGBA{R: 30, G: 41, B: 59, A: 255}      // #1e293b
		rt.ChromeSurface = color.RGBA{R: 15, G: 23, B: 42, A: 255} // #0f172a
		rt.ChromeBorder = color.RGBA{R: 71, G: 85, B: 105, A: 180} // #475569
		rt.ChromeDivider = color.RGBA{R: 51, G: 65, B: 85, A: 230} // #334155
		rt.URLPillBg = color.RGBA{R: 15, G: 23, B: 42, A: 225}
		rt.URLPillBorder = color.RGBA{R: 71, G: 85, B: 105, A: 140}
		rt.URLPillText = color.RGBA{R: 203, G: 213, B: 225, A: 255}
		rt.BarBg = color.RGBA{R: 15, G: 23, B: 42, A: 226}
		rt.MinimalPillBg = color.RGBA{R: 15, G: 23, B: 42, A: 222}
		rt.MinimalPillEdge = color.RGBA{R: 148, G: 163, B: 184, A: 92}
		rt.MinimalPillText = color.RGBA{R: 248, G: 250, B: 252, A: 255}
		rt.TextPrimary = color.RGBA{R: 248, G: 250, B: 252, A: 255}
		rt.TextSecondary = color.RGBA{R: 203, G: 213, B: 225, A: 255}
		rt.TextMuted = color.RGBA{R: 148, G: 163, B: 184, A: 255}
		rt.FooterRule = color.RGBA{R: 51, G: 65, B: 85, A: 180}
		rt.ShadowColor = color.RGBA{R: 2, G: 6, B: 23, A: 255}
		rt.ShadowAlphaScale = 1.0
	}

	// Explicit color overrides.
	if strings.TrimSpace(t.Accent) != "" {
		if c, err := ParseHexColor(t.Accent); err == nil {
			rt.Accent = c
			rt.AccentSecondary = lerpRGBA(c, color.RGBA{R: 255, G: 255, B: 255, A: 255}, 0.25)
		}
	}
	if strings.TrimSpace(t.BackdropStart) != "" {
		if c, err := ParseHexColor(t.BackdropStart); err == nil {
			rt.BackdropStart = c
			if strings.TrimSpace(t.BackdropEnd) == "" {
				rt.BackdropEnd = c
			}
		}
	}
	if strings.TrimSpace(t.BackdropEnd) != "" {
		if c, err := ParseHexColor(t.BackdropEnd); err == nil {
			rt.BackdropEnd = c
		}
	}

	// Derive accent-harmonized pill surfaces.
	if rt.Dark {
		rt.RolePillBg = color.RGBA{
			R: uint8(min(255, int(rt.Accent.R)/3+18)),
			G: uint8(min(255, int(rt.Accent.G)/3+24)),
			B: uint8(min(255, int(rt.Accent.B)/3+40)),
			A: 245,
		}
		rt.RolePillText = color.RGBA{R: 248, G: 250, B: 252, A: 255}
		rt.StepPillBg = lerpRGBA(rt.ChromeBg, rt.Accent, 0.14)
		rt.StepPillBg.A = 242
		rt.StepPillBorder = color.RGBA{R: rt.Accent.R, G: rt.Accent.G, B: rt.Accent.B, A: 215}
		rt.StepPillText = lerpRGBA(rt.Accent, color.RGBA{R: 255, G: 255, B: 255, A: 255}, 0.65)
	} else {
		rt.RolePillBg = lerpRGBA(color.RGBA{R: 255, G: 255, B: 255, A: 255}, rt.Accent, 0.14)
		rt.RolePillBg.A = 250
		rt.RolePillText = darkenAccentForLight(rt.Accent)
		rt.StepPillBg = lerpRGBA(color.RGBA{R: 255, G: 255, B: 255, A: 255}, rt.Accent, 0.10)
		rt.StepPillBg.A = 250
		rt.StepPillBorder = color.RGBA{R: rt.Accent.R, G: rt.Accent.G, B: rt.Accent.B, A: 175}
		rt.StepPillText = darkenAccentForLight(rt.Accent)
	}

	rt.FadeColorHex = FormatHexColor(rt.BackdropStart)
	rt.PadColorHex = FormatHexColor(rt.ChromeSurface)

	rt.HideFooter = t.HideFooter
	if name := strings.TrimSpace(t.BrandName); name != "" {
		rt.BrandName = name
	} else {
		rt.BrandName = defaultBrandName
	}
	rt.BrandURL = strings.TrimSpace(t.BrandURL)
	rt.FontPath = strings.TrimSpace(t.FontPath)
	rt.CursorScale = clampCursorScale(t.CursorScale)

	return rt
}

func darkenAccentForLight(accent color.RGBA) color.RGBA {
	return color.RGBA{
		R: clampByte(float64(accent.R) * 0.62),
		G: clampByte(float64(accent.G) * 0.62),
		B: clampByte(float64(accent.B) * 0.72),
		A: 255,
	}
}

func clampCursorScale(scale float64) float64 {
	if scale <= 0 {
		return defaultCursorSize
	}
	if scale < minCursorScale {
		return minCursorScale
	}
	if scale > maxCursorScale {
		return maxCursorScale
	}
	return scale
}
