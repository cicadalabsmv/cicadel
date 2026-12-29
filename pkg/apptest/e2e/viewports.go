package e2e

import (
	"fmt"
	"strconv"
	"strings"
)

// Viewport defines emulated browser viewport dimensions and device metrics.
type Viewport struct {
	Name   string
	Width  int
	Height int
	DPR    float64
	Mobile bool
}

var (
	// ViewportDesktop is the default desktop viewport (1280x800).
	ViewportDesktop = Viewport{Name: "desktop", Width: 1280, Height: 800, DPR: 1, Mobile: false}
	// ViewportTablet is the standard tablet viewport (768x1024).
	ViewportTablet = Viewport{Name: "tablet", Width: 768, Height: 1024, DPR: 1, Mobile: false}
	// ViewportMobile is the standard mobile phone viewport (390x844).
	ViewportMobile = Viewport{Name: "mobile", Width: 390, Height: 844, DPR: 1, Mobile: true}
	// ViewportIPhone is the standard iPhone viewport (393x852).
	ViewportIPhone = Viewport{Name: "iphone", Width: 393, Height: 852, DPR: 1, Mobile: true}
	// ViewportPixel is the standard Google Pixel viewport (412x915).
	ViewportPixel = Viewport{Name: "pixel", Width: 412, Height: 915, DPR: 1, Mobile: true}
)

// ParseViewport parses a preset name ("desktop", "tablet", "mobile", "iphone",
// "pixel", or empty for desktop) or a custom "WxH" string (1..4096) into a
// Viewport.
func ParseViewport(raw string) (Viewport, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "desktop":
		return ViewportDesktop, nil
	case "tablet":
		return ViewportTablet, nil
	case "mobile":
		return ViewportMobile, nil
	case "iphone":
		return ViewportIPhone, nil
	case "pixel":
		return ViewportPixel, nil
	}
	a, b, ok := strings.Cut(s, "x")
	if !ok {
		return Viewport{}, fmt.Errorf("e2e: invalid viewport %q: expected desktop, tablet, mobile, iphone, pixel, or WxH", raw)
	}
	w, errW := strconv.Atoi(strings.TrimSpace(a))
	h, errH := strconv.Atoi(strings.TrimSpace(b))
	if errW != nil || errH != nil || w < 1 || h < 1 || w > 4096 || h > 4096 {
		return Viewport{}, fmt.Errorf("e2e: invalid viewport %q: dimensions must be 1..4096", raw)
	}
	return Viewport{
		Name:   fmt.Sprintf("%dx%d", w, h),
		Width:  w,
		Height: h,
		DPR:    1,
		Mobile: w <= 480,
	}, nil
}

// ParseViewportList parses a comma-separated list of viewport presets or WxH
// dimensions (for example "iphone,pixel,desktop") or "all" (expanding to
// desktop, tablet, iphone, pixel), deduplicating by canonical Name while
// preserving order.
func ParseViewportList(raw string) ([]Viewport, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []Viewport{ViewportDesktop}, nil
	}

	parts := strings.Split(trimmed, ",")
	out := make([]Viewport, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))

	appendUnique := func(vp Viewport) {
		key := strings.ToLower(strings.TrimSpace(vp.Name))
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, vp)
	}

	for _, part := range parts {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "" {
			return nil, fmt.Errorf("e2e: invalid viewport list %q: empty entry", raw)
		}
		if tok == "all" {
			for _, vp := range []Viewport{ViewportDesktop, ViewportTablet, ViewportIPhone, ViewportPixel} {
				appendUnique(vp)
			}
			continue
		}
		vp, err := ParseViewport(tok)
		if err != nil {
			return nil, err
		}
		appendUnique(vp)
	}
	return out, nil
}

func (v Viewport) normalized() Viewport {
	if v.Width <= 0 || v.Height <= 0 {
		return ViewportDesktop
	}
	if v.DPR <= 0 {
		v.DPR = 1
	}
	if strings.TrimSpace(v.Name) == "" {
		switch {
		case v.Width == ViewportDesktop.Width && v.Height == ViewportDesktop.Height && !v.Mobile:
			v.Name = ViewportDesktop.Name
		case v.Width == ViewportTablet.Width && v.Height == ViewportTablet.Height && !v.Mobile:
			v.Name = ViewportTablet.Name
		case v.Width == ViewportMobile.Width && v.Height == ViewportMobile.Height && v.Mobile:
			v.Name = ViewportMobile.Name
		case v.Width == ViewportIPhone.Width && v.Height == ViewportIPhone.Height && v.Mobile:
			v.Name = ViewportIPhone.Name
		case v.Width == ViewportPixel.Width && v.Height == ViewportPixel.Height && v.Mobile:
			v.Name = ViewportPixel.Name
		default:
			v.Name = fmt.Sprintf("%dx%d", v.Width, v.Height)
		}
	}
	return v
}
