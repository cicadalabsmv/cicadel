package e2e

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

// VideoProfile controls recording pacing, frame rate, and encoding quality when
// video recording is enabled. When RecordVideo is false, all profiles incur
// zero runtime overhead.
type VideoProfile string

const (
	// VideoProfileFast disables artificial glide/typing/settle delays while
	// still capturing 15fps clips (with cursor/ripples if enabled).
	VideoProfileFast VideoProfile = "fast"
	// VideoProfileReview (default) provides human-readable review pacing at 24fps.
	VideoProfileReview VideoProfile = "review"
	// VideoProfileShowcase provides cinematic demo pacing (~1.35x review) at 30fps.
	VideoProfileShowcase VideoProfile = "showcase"
)

// VideoOverlayMode selects how workflow metadata and step captions are rendered
// during composition.
type VideoOverlayMode string

const (
	// VideoOverlayReview renders intro title cards and lower-third context/step bars.
	VideoOverlayReview VideoOverlayMode = "review"
	// VideoOverlayMinimal renders crisp chapter intro cards (unless disabled) and floats bottom-center chapter/step pills.
	VideoOverlayMinimal VideoOverlayMode = "minimal"
	// VideoOverlayClean omits intro cards, lower-third bars, and step captions.
	VideoOverlayClean VideoOverlayMode = "clean"
)

// VideoOptions configures video recording pacing, cursor rendering, and
// presentation defaults on e2e.Options.
type VideoOptions struct {
	// Profile selects the recording profile (env: CICADEL_E2E_PROFILE, default "review").
	Profile VideoProfile
	// FPS overrides output frame rate (env: CICADEL_E2E_FPS, defaults: fast=15, review=24, showcase=30).
	FPS int
	// Cursor enables animated cursor/ripples/highlights when recording
	// (env: CICADEL_E2E_CURSOR, default true when recording).
	Cursor *bool
	// SlowMo adds an optional extra delay after each interaction (env: CICADEL_E2E_SLOW_MO, capped at 5s).
	SlowMo time.Duration
	// Overlay selects the overlay style (env: CICADEL_E2E_OVERLAY, default "review", or "minimal" for showcase).
	Overlay VideoOverlayMode
	// BrowserFrame wraps recorded viewports in a showcase browser window frame (env: CICADEL_E2E_FRAME).
	BrowserFrame bool
	// Theme configures brand and marketing styling (env: CICADEL_E2E_THEME,
	// CICADEL_E2E_THEME_FILE, CICADEL_E2E_ACCENT, CICADEL_E2E_BG,
	// CICADEL_E2E_FRAME_STYLE, CICADEL_E2E_BRAND, CICADEL_E2E_BRAND_URL,
	// CICADEL_E2E_FONT, CICADEL_E2E_CURSOR_SCALE).
	Theme video.Theme
}

// Pacing holds the timing and encoding parameters for a recording profile.
type Pacing struct {
	NavSettle          time.Duration
	MinMove            time.Duration
	MaxMove            time.Duration
	HoverDelay         time.Duration
	PressDuration      time.Duration
	PostClickDelay     time.Duration
	TypeCharDelay      time.Duration
	MaxFieldType       time.Duration
	PostTypeDelay      time.Duration
	DropdownOpenDelay  time.Duration
	DropdownHoverDelay time.Duration
	StepDelay          time.Duration
	ScrollSettle       time.Duration
	EndHold            time.Duration
	FPS                int
	CRF                int
}

// ParseVideoProfile parses a recording profile string ("fast", "review",
// "showcase", or alias "demo"). Empty input defaults to VideoProfileReview.
func ParseVideoProfile(raw string) (VideoProfile, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "review":
		return VideoProfileReview, nil
	case "fast":
		return VideoProfileFast, nil
	case "showcase", "demo":
		return VideoProfileShowcase, nil
	default:
		return "", fmt.Errorf("e2e: invalid video profile %q: expected fast, review, or showcase (alias: demo)", raw)
	}
}

// ParseVideoOverlay parses an overlay mode string ("review", "minimal", or
// "clean"). Empty input defaults to VideoOverlayReview.
func ParseVideoOverlay(raw string) (VideoOverlayMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "review":
		return VideoOverlayReview, nil
	case "minimal":
		return VideoOverlayMinimal, nil
	case "clean":
		return VideoOverlayClean, nil
	default:
		return "", fmt.Errorf("e2e: invalid video overlay mode %q: expected review, minimal, or clean", raw)
	}
}

// PacingForProfile returns the recording pacing and encoding parameters for p.
func PacingForProfile(p VideoProfile) Pacing {
	switch p {
	case VideoProfileFast:
		return Pacing{
			EndHold: 500 * time.Millisecond,
			FPS:     15,
			CRF:     23,
		}
	case VideoProfileShowcase:
		return Pacing{
			NavSettle:          600 * time.Millisecond,
			MinMove:            280 * time.Millisecond,
			MaxMove:            620 * time.Millisecond,
			HoverDelay:         150 * time.Millisecond,
			PressDuration:      95 * time.Millisecond,
			PostClickDelay:     360 * time.Millisecond,
			TypeCharDelay:      45 * time.Millisecond,
			MaxFieldType:       1300 * time.Millisecond,
			PostTypeDelay:      240 * time.Millisecond,
			DropdownOpenDelay:  220 * time.Millisecond,
			DropdownHoverDelay: 180 * time.Millisecond,
			StepDelay:          260 * time.Millisecond,
			ScrollSettle:       340 * time.Millisecond,
			EndHold:            1400 * time.Millisecond,
			FPS:                30,
			CRF:                19,
		}
	default: // VideoProfileReview
		return Pacing{
			NavSettle:          400 * time.Millisecond,
			MinMove:            220 * time.Millisecond,
			MaxMove:            460 * time.Millisecond,
			HoverDelay:         110 * time.Millisecond,
			PressDuration:      75 * time.Millisecond,
			PostClickDelay:     250 * time.Millisecond,
			TypeCharDelay:      32 * time.Millisecond,
			MaxFieldType:       900 * time.Millisecond,
			PostTypeDelay:      180 * time.Millisecond,
			DropdownOpenDelay:  160 * time.Millisecond,
			DropdownHoverDelay: 130 * time.Millisecond,
			StepDelay:          180 * time.Millisecond,
			ScrollSettle:       250 * time.Millisecond,
			EndHold:            950 * time.Millisecond,
			FPS:                24,
			CRF:                21,
		}
	}
}

// CursorEnabled reports whether cursor compositing is enabled on o.
func (o VideoOptions) CursorEnabled() bool {
	if o.Cursor == nil {
		return true
	}
	return *o.Cursor
}

func boolPtr(v bool) *bool {
	return &v
}

func resolveVideoOptions(t testing.TB, opts VideoOptions, recordVideo bool) VideoOptions {
	t.Helper()

	if strings.TrimSpace(string(opts.Profile)) == "" {
		if envProf := strings.TrimSpace(os.Getenv("CICADEL_E2E_PROFILE")); envProf != "" {
			prof, err := ParseVideoProfile(envProf)
			if err != nil {
				t.Fatalf("e2e: invalid CICADEL_E2E_PROFILE: %v", err)
			}
			opts.Profile = prof
		} else {
			opts.Profile = VideoProfileReview
		}
	} else {
		prof, err := ParseVideoProfile(string(opts.Profile))
		if err != nil {
			t.Fatalf("e2e: invalid Video.Profile: %v", err)
		}
		opts.Profile = prof
	}

	pacing := PacingForProfile(opts.Profile)

	if opts.FPS <= 0 {
		if envFPS := strings.TrimSpace(os.Getenv("CICADEL_E2E_FPS")); envFPS != "" {
			v, err := strconv.Atoi(envFPS)
			if err != nil || v < 1 || v > 60 {
				t.Fatalf("e2e: invalid CICADEL_E2E_FPS %q: must be an integer between 1 and 60", envFPS)
			}
			opts.FPS = v
		} else {
			opts.FPS = pacing.FPS
		}
	} else if opts.FPS > 60 {
		opts.FPS = 60
	}

	if opts.Cursor == nil {
		if envCur := strings.ToLower(strings.TrimSpace(os.Getenv("CICADEL_E2E_CURSOR"))); envCur != "" {
			switch envCur {
			case "0", "false", "no", "off":
				opts.Cursor = boolPtr(false)
			case "1", "true", "yes", "on":
				opts.Cursor = boolPtr(true)
			default:
				t.Fatalf("e2e: invalid CICADEL_E2E_CURSOR %q: expected true/false or 1/0", envCur)
			}
		} else {
			opts.Cursor = boolPtr(recordVideo)
		}
	}

	if opts.SlowMo <= 0 {
		if envSlow := strings.TrimSpace(os.Getenv("CICADEL_E2E_SLOW_MO")); envSlow != "" {
			d, err := time.ParseDuration(envSlow)
			if err != nil || d < 0 {
				t.Fatalf("e2e: invalid CICADEL_E2E_SLOW_MO %q: %v", envSlow, err)
			}
			opts.SlowMo = d
		}
	}
	if opts.SlowMo > maxBeatDuration {
		opts.SlowMo = maxBeatDuration
	}
	if opts.SlowMo < 0 {
		opts.SlowMo = 0
	}

	if strings.TrimSpace(string(opts.Overlay)) == "" {
		if envOv := strings.TrimSpace(os.Getenv("CICADEL_E2E_OVERLAY")); envOv != "" {
			ov, err := ParseVideoOverlay(envOv)
			if err != nil {
				t.Fatalf("e2e: invalid CICADEL_E2E_OVERLAY: %v", err)
			}
			opts.Overlay = ov
		} else if opts.Profile == VideoProfileShowcase {
			opts.Overlay = VideoOverlayMinimal
		} else {
			opts.Overlay = VideoOverlayReview
		}
	} else {
		ov, err := ParseVideoOverlay(string(opts.Overlay))
		if err != nil {
			t.Fatalf("e2e: invalid Video.Overlay: %v", err)
		}
		opts.Overlay = ov
	}

	if !opts.BrowserFrame {
		envFrame := strings.ToLower(strings.TrimSpace(os.Getenv("CICADEL_E2E_FRAME")))
		if envFrame == "1" || envFrame == "true" || envFrame == "yes" {
			opts.BrowserFrame = true
		}
	}

	opts.Theme, opts.BrowserFrame = resolveVideoTheme(t, opts.Theme, opts.BrowserFrame)

	return opts
}

func resolveVideoTheme(t testing.TB, explicit video.Theme, browserFrame bool) (video.Theme, bool) {
	t.Helper()

	var base video.Theme
	if themeFile := strings.TrimSpace(os.Getenv("CICADEL_E2E_THEME_FILE")); themeFile != "" {
		loaded, err := video.LoadThemeFile(themeFile)
		if err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_THEME_FILE: %v", err)
		}
		base = loaded
	}

	var envTheme video.Theme
	if envPreset := strings.TrimSpace(os.Getenv("CICADEL_E2E_THEME")); envPreset != "" {
		preset, err := video.ParseThemePreset(envPreset)
		if err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_THEME: %v", err)
		}
		envTheme.Preset = preset
	}
	if envAccent := strings.TrimSpace(os.Getenv("CICADEL_E2E_ACCENT")); envAccent != "" {
		c, err := video.ParseHexColor(envAccent)
		if err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_ACCENT: %v", err)
		}
		envTheme.Accent = video.FormatHexColor(c)
	}
	if envBG := strings.TrimSpace(os.Getenv("CICADEL_E2E_BG")); envBG != "" {
		sHex, eHex, err := video.ParseBackdropColors(envBG)
		if err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_BG: %v", err)
		}
		envTheme.BackdropStart = sHex
		envTheme.BackdropEnd = eHex
	}
	if envFrameStyle := strings.TrimSpace(os.Getenv("CICADEL_E2E_FRAME_STYLE")); envFrameStyle != "" {
		fs, err := video.ParseFrameStyle(envFrameStyle)
		if err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_FRAME_STYLE: %v", err)
		}
		envTheme.FrameStyle = fs
		browserFrame = true
	}
	if envBrand := strings.TrimSpace(os.Getenv("CICADEL_E2E_BRAND")); envBrand != "" {
		envTheme.BrandName = envBrand
	}
	if envBrandURL := strings.TrimSpace(os.Getenv("CICADEL_E2E_BRAND_URL")); envBrandURL != "" {
		envTheme.BrandURL = envBrandURL
	}
	if envFont := strings.TrimSpace(os.Getenv("CICADEL_E2E_FONT")); envFont != "" {
		if err := video.ValidateFontPath(envFont); err != nil {
			t.Fatalf("e2e: invalid CICADEL_E2E_FONT: %v", err)
		}
		envTheme.FontPath = envFont
	}
	if envScale := strings.TrimSpace(os.Getenv("CICADEL_E2E_CURSOR_SCALE")); envScale != "" {
		v, err := strconv.ParseFloat(envScale, 64)
		if err != nil || v < 0.5 || v > 2.0 {
			t.Fatalf("e2e: invalid CICADEL_E2E_CURSOR_SCALE %q: must be a float between 0.5 and 2.0", envScale)
		}
		envTheme.CursorScale = v
	}

	merged := video.MergeTheme(base, envTheme)
	merged = video.MergeTheme(merged, explicit)
	if strings.TrimSpace(explicit.FrameStyle) != "" {
		browserFrame = true
	}
	if err := video.ValidateTheme(merged); err != nil {
		t.Fatalf("e2e: invalid Video.Theme: %v", err)
	}
	return merged, browserFrame
}
