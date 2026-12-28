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
)

// ParseViewport parses a preset name ("desktop", "tablet", "mobile", or empty
// for desktop) or a custom "WxH" string (1..4096) into a Viewport.
func ParseViewport(raw string) (Viewport, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "desktop":
		return ViewportDesktop, nil
	case "tablet":
		return ViewportTablet, nil
	case "mobile":
		return ViewportMobile, nil
	}
	a, b, ok := strings.Cut(s, "x")
	if !ok {
		return Viewport{}, fmt.Errorf("e2e: invalid viewport %q: expected desktop, tablet, mobile, or WxH", raw)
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
		default:
			v.Name = fmt.Sprintf("%dx%d", v.Width, v.Height)
		}
	}
	return v
}
