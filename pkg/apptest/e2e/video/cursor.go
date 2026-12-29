package video

import (
	"image"
	"image/color"
	"math"
	"sync"
)

// PointerStyle selects the cursor visual sprite for a segment.
type PointerStyle string

const (
	PointerArrow PointerStyle = "arrow"
	PointerHand  PointerStyle = "pointer"
	PointerText  PointerStyle = "text"
)

// Rect describes an element bounding box in viewport CSS pixels.
type Rect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// CursorSegment records a smooth quadratic-Bezier pointer glide between two
// points over [StartMS, EndMS] relative to clip start.
type CursorSegment struct {
	StartMS int64        `json:"start_ms"`
	EndMS   int64        `json:"end_ms"`
	FromX   float64      `json:"from_x"`
	FromY   float64      `json:"from_y"`
	CtrlX   float64      `json:"ctrl_x"`
	CtrlY   float64      `json:"ctrl_y"`
	ToX     float64      `json:"to_x"`
	ToY     float64      `json:"to_y"`
	Style   PointerStyle `json:"style,omitempty"`
}

// ClickEvent records a pointer press/release and expanding click ripple.
type ClickEvent struct {
	AtMS       int64   `json:"at_ms"`
	ReleaseMS  int64   `json:"release_ms,omitempty"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	DurationMS int64   `json:"duration_ms,omitempty"`
}

// HighlightEvent records a subtle target bounding-box glow during an interaction.
type HighlightEvent struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
	Box     Rect  `json:"box"`
}

// DropdownOption describes a single <option> item inside a native <select>.
type DropdownOption struct {
	Label    string `json:"label"`
	Selected bool   `json:"selected,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// DropdownEvent records the lifecycle and geometry of a native <select> popup
// so headless recordings can render the menu cleanly in pure Go.
type DropdownEvent struct {
	OpenMS      int64            `json:"open_ms"`
	CloseMS     int64            `json:"close_ms"`
	Anchor      Rect             `json:"anchor"`
	Options     []DropdownOption `json:"options"`
	TargetIndex int              `json:"target_index"`
	Dark        bool             `json:"dark,omitempty"`
	ViewportW   int              `json:"viewport_w,omitempty"`
	ViewportH   int              `json:"viewport_h,omitempty"`
	FontSize    float64          `json:"font_size,omitempty"`
}

// DropdownLayout holds the deterministic geometry of a rendered <select> menu.
type DropdownLayout struct {
	Menu           Rect
	OpenAbove      bool
	WindowStart    int
	VisibleCount   int
	RowRects       []Rect
	TargetRowIndex int
	TargetCenterX  float64
	TargetCenterY  float64
}

// TargetRowCenter returns the viewport CSS pixel center of the target option row.
func (l DropdownLayout) TargetRowCenter() (float64, float64) {
	return l.TargetCenterX, l.TargetCenterY
}

// PointerTimeline holds all cursor motion, click ripple, highlight, and native
// dropdown telemetry captured during a clip recording.
type PointerTimeline struct {
	Segments   []CursorSegment  `json:"segments,omitempty"`
	Clicks     []ClickEvent     `json:"clicks,omitempty"`
	Highlights []HighlightEvent `json:"highlights,omitempty"`
	Dropdowns  []DropdownEvent  `json:"dropdowns,omitempty"`
}

// ActiveRipple represents an expanding click ripple at progress in [0, 1].
type ActiveRipple struct {
	X        float64
	Y        float64
	Progress float64
}

// ActiveHighlight represents an active target element highlight box with alpha in [0, 1].
type ActiveHighlight struct {
	Box   Rect
	Alpha float64
}

// ActiveDropdown represents an open or animating native <select> menu at a
// specific clip timestamp.
type ActiveDropdown struct {
	OpenProgress float64
	Anchor       Rect
	Options      []DropdownOption
	TargetIndex  int
	HoverIndex   int
	Dark         bool
	Closing      bool
	FontSize     float64
}

// PointerCompositeOptions configures cursor, ripple, highlight, and dropdown
// compositing onto recorded video frames.
type PointerCompositeOptions struct {
	Accent      color.RGBA
	FontPath    string
	CursorScale float64
}

// CursorState is the evaluated pointer state at a specific clip timestamp.
type CursorState struct {
	Visible    bool
	Opacity    float64
	X          float64
	Y          float64
	Style      PointerStyle
	Pressed    bool
	Ripples    []ActiveRipple
	Highlights []ActiveHighlight
	Dropdowns  []ActiveDropdown
}

const (
	dropdownMaxVisibleRows = 8
	dropdownRowHeight      = 34.0
	dropdownPadY           = 6.0
	dropdownGap            = 4.0
	dropdownMinWidth       = 160.0
	dropdownViewportMargin = 8.0
	dropdownRowInsetX      = 5.0
	dropdownOpenFadeMS     = 130.0
	dropdownCloseFadeMS    = 100.0
)

// ComputeDropdownLayout deterministically computes the popover bounding rect,
// visible option window (max 8 rows centered around targetIdx), individual row
// rects, and exact target row center in viewport CSS pixels.
func ComputeDropdownLayout(viewportW, viewportH int, anchor Rect, options []DropdownOption, targetIdx int) DropdownLayout {
	total := len(options)
	if total == 0 {
		return DropdownLayout{TargetRowIndex: -1}
	}
	if viewportW <= 0 {
		viewportW = 1280
	}
	if viewportH <= 0 {
		viewportH = 800
	}
	vpW := float64(viewportW)
	vpH := float64(viewportH)

	visCount := min(total, dropdownMaxVisibleRows)
	// Shrink visible row count only if viewport is unusually short.
	maxRowsInVP := int(math.Floor((vpH - 2*dropdownViewportMargin - 2*dropdownPadY) / dropdownRowHeight))
	if maxRowsInVP >= 1 && visCount > maxRowsInVP {
		visCount = maxRowsInVP
	}

	winStart := 0
	if total > visCount {
		clampedTarget := targetIdx
		if clampedTarget < 0 {
			clampedTarget = 0
		} else if clampedTarget >= total {
			clampedTarget = total - 1
		}
		winStart = clampedTarget - visCount/2
		if winStart < 0 {
			winStart = 0
		}
		if winStart+visCount > total {
			winStart = total - visCount
		}
	}

	maxAllowedW := math.Max(80, vpW-2*dropdownViewportMargin)
	menuW := math.Max(anchor.W, dropdownMinWidth)
	if menuW > maxAllowedW {
		menuW = maxAllowedW
	}
	menuX := anchor.X
	if menuX+menuW > vpW-dropdownViewportMargin {
		menuX = vpW - dropdownViewportMargin - menuW
	}
	if menuX < dropdownViewportMargin {
		menuX = dropdownViewportMargin
	}

	menuH := float64(visCount)*dropdownRowHeight + 2*dropdownPadY
	spaceBelow := (vpH - dropdownViewportMargin) - (anchor.Y + anchor.H + dropdownGap)
	spaceAbove := (anchor.Y - dropdownGap) - dropdownViewportMargin

	openAbove := false
	menuY := anchor.Y + anchor.H + dropdownGap
	if spaceBelow < menuH && (spaceAbove >= menuH || spaceAbove > spaceBelow) {
		openAbove = true
		menuY = anchor.Y - dropdownGap - menuH
	}
	if menuY+menuH > vpH-dropdownViewportMargin {
		menuY = vpH - dropdownViewportMargin - menuH
	}
	if menuY < dropdownViewportMargin {
		menuY = dropdownViewportMargin
	}

	rowW := math.Max(1, menuW-2*dropdownRowInsetX)
	rowRects := make([]Rect, visCount)
	for i := 0; i < visCount; i++ {
		rowRects[i] = Rect{
			X: menuX + dropdownRowInsetX,
			Y: menuY + dropdownPadY + float64(i)*dropdownRowHeight,
			W: rowW,
			H: dropdownRowHeight,
		}
	}

	targetRowIdx := -1
	if targetIdx >= winStart && targetIdx < winStart+visCount {
		targetRowIdx = targetIdx - winStart
	}

	var centerX, centerY float64
	if targetRowIdx >= 0 {
		r := rowRects[targetRowIdx]
		centerX = r.X + r.W*0.5
		centerY = r.Y + r.H*0.5
	} else {
		centerX = menuX + menuW*0.5
		centerY = menuY + menuH*0.5
	}

	return DropdownLayout{
		Menu:           Rect{X: menuX, Y: menuY, W: menuW, H: menuH},
		OpenAbove:      openAbove,
		WindowStart:    winStart,
		VisibleCount:   visCount,
		RowRects:       rowRects,
		TargetRowIndex: targetRowIdx,
		TargetCenterX:  centerX,
		TargetCenterY:  centerY,
	}
}

// CubicEaseInOut maps t in [0, 1] with smooth cubic ease-in-out timing.
func CubicEaseInOut(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	if t < 0.5 {
		return 4 * t * t * t
	}
	p := -2*t + 2
	return 1 - (p*p*p)/2
}

// EvalQuadBezier evaluates a quadratic Bezier curve at parameter u in [0, 1].
func EvalQuadBezier(fromX, fromY, ctrlX, ctrlY, toX, toY, u float64) (float64, float64) {
	if u <= 0 {
		return fromX, fromY
	}
	if u >= 1 {
		return toX, toY
	}
	inv := 1 - u
	x := inv*inv*fromX + 2*inv*u*ctrlX + u*u*toX
	y := inv*inv*fromY + 2*inv*u*ctrlY + u*u*toY
	return x, y
}

// ComputeBezierControlPoint calculates a subtle, human-like arc control point
// between (fromX, fromY) and (toX, toY).
func ComputeBezierControlPoint(fromX, fromY, toX, toY float64) (float64, float64) {
	mx := (fromX + toX) * 0.5
	my := (fromY + toY) * 0.5
	dx := toX - fromX
	dy := toY - fromY
	dist := math.Hypot(dx, dy)
	if dist < 4 {
		return mx, my
	}
	nx := -dy / dist
	ny := dx / dist
	// Favor a gentle upward/natural arc rather than dipping sharply downward.
	if ny > 0.25 {
		nx = -nx
		ny = -ny
	}
	arc := math.Min(36, dist*0.12)
	return mx + nx*arc, my + ny*arc
}

// Evaluate computes the exact cursor position, style, press state, opacity,
// active click ripples, and active highlight boxes at clip timestamp tMS.
func (tl *PointerTimeline) Evaluate(tMS float64) CursorState {
	if tl == nil {
		return CursorState{}
	}
	var st CursorState

	// Evaluate segments.
	if len(tl.Segments) > 0 {
		firstStart := float64(tl.Segments[0].StartMS)
		for _, seg := range tl.Segments[1:] {
			if s := float64(seg.StartMS); s < firstStart {
				firstStart = s
			}
		}

		activeIdx := -1
		for i, seg := range tl.Segments {
			if float64(seg.StartMS) <= tMS {
				if activeIdx < 0 || seg.StartMS >= tl.Segments[activeIdx].StartMS {
					activeIdx = i
				}
			}
		}
		if activeIdx >= 0 {
			seg := tl.Segments[activeIdx]
			st.Visible = true
			fade := (tMS - firstStart) / 120.0
			if fade < 0 {
				fade = 0
			}
			if fade > 1 {
				fade = 1
			}
			// Keep cursor immediately legible on instantaneous segments.
			if fade < 0.25 {
				fade = 0.25
			}
			st.Opacity = fade

			st.Style = seg.Style
			if st.Style == "" {
				st.Style = PointerArrow
			}

			if seg.EndMS <= seg.StartMS || tMS >= float64(seg.EndMS) {
				st.X = seg.ToX
				st.Y = seg.ToY
			} else {
				rawT := (tMS - float64(seg.StartMS)) / float64(seg.EndMS-seg.StartMS)
				u := CubicEaseInOut(rawT)
				st.X, st.Y = EvalQuadBezier(seg.FromX, seg.FromY, seg.CtrlX, seg.CtrlY, seg.ToX, seg.ToY, u)
			}
		}
	}

	// Evaluate clicks (press state + ripples) and fallback cursor visibility when
	// clicks exist without preceding segments.
	for _, c := range tl.Clicks {
		at := float64(c.AtMS)
		if !st.Visible && tMS >= at {
			st.Visible = true
			st.Opacity = 1
			st.X = c.X
			st.Y = c.Y
			st.Style = PointerHand
		}
		rel := float64(c.ReleaseMS)
		if rel <= at {
			rel = at + 90
		}
		if tMS >= at && tMS <= rel {
			st.Pressed = true
		}
		dur := float64(c.DurationMS)
		if dur <= 0 {
			dur = 420
		}
		if tMS >= at && tMS <= at+dur {
			st.Ripples = append(st.Ripples, ActiveRipple{
				X:        c.X,
				Y:        c.Y,
				Progress: clamp01((tMS - at) / dur),
			})
		}
	}

	// Evaluate target highlights with smooth ease-in/ease-out envelope.
	for _, h := range tl.Highlights {
		if h.Box.W <= 0 || h.Box.H <= 0 {
			continue
		}
		start := float64(h.StartMS)
		end := float64(h.EndMS)
		if end <= start {
			end = start + 380
		}
		if tMS < start || tMS > end {
			continue
		}
		p := clamp01((tMS - start) / (end - start))
		var alpha float64
		if p < 0.15 {
			alpha = p / 0.15
		} else {
			q := (p - 0.15) / 0.85
			inv := 1 - q
			alpha = inv * inv
		}
		if alpha > 0.01 {
			st.Highlights = append(st.Highlights, ActiveHighlight{
				Box:   h.Box,
				Alpha: alpha,
			})
		}
	}

	// Evaluate native <select> dropdown menus with smooth open/close fade and
	// live hover index tracking from the evaluated cursor position.
	for _, d := range tl.Dropdowns {
		if len(d.Options) == 0 || d.Anchor.W <= 0 || d.Anchor.H <= 0 {
			continue
		}
		open := float64(d.OpenMS)
		closeAt := float64(d.CloseMS)
		if closeAt < open {
			closeAt = open
		}
		if tMS < open || tMS > closeAt+dropdownCloseFadeMS {
			continue
		}

		var openProg float64
		closing := tMS > closeAt
		if !closing {
			if tMS < open+dropdownOpenFadeMS {
				p := clamp01((tMS - open) / dropdownOpenFadeMS)
				inv := 1 - p
				openProg = 1 - inv*inv*inv
			} else {
				openProg = 1.0
			}
		} else {
			peak := 1.0
			if closeAt-open < dropdownOpenFadeMS {
				p := clamp01((closeAt - open) / dropdownOpenFadeMS)
				inv := 1 - p
				peak = 1 - inv*inv*inv
			}
			p := clamp01((tMS - closeAt) / dropdownCloseFadeMS)
			inv := 1 - p
			openProg = peak * inv * inv
		}
		if openProg <= 0.01 {
			continue
		}

		vpW, vpH := d.ViewportW, d.ViewportH
		if vpW <= 0 {
			vpW = 1280
		}
		if vpH <= 0 {
			vpH = 800
		}
		layout := ComputeDropdownLayout(vpW, vpH, d.Anchor, d.Options, d.TargetIndex)
		hoverIdx := -1
		if st.Visible && st.X >= layout.Menu.X && st.X <= layout.Menu.X+layout.Menu.W {
			for i, row := range layout.RowRects {
				if st.Y >= row.Y && st.Y < row.Y+row.H {
					origIdx := layout.WindowStart + i
					if origIdx >= 0 && origIdx < len(d.Options) && !d.Options[origIdx].Disabled {
						hoverIdx = origIdx
					}
					break
				}
			}
		}
		if closing && hoverIdx < 0 && d.TargetIndex >= 0 && d.TargetIndex < len(d.Options) && !d.Options[d.TargetIndex].Disabled {
			hoverIdx = d.TargetIndex
		}

		st.Dropdowns = append(st.Dropdowns, ActiveDropdown{
			OpenProgress: openProg,
			Anchor:       d.Anchor,
			Options:      d.Options,
			TargetIndex:  d.TargetIndex,
			HoverIndex:   hoverIdx,
			Dark:         d.Dark,
			Closing:      closing,
			FontSize:     clampDropdownFontSize(d.FontSize),
		})
	}

	return st
}

// LastEventMS returns the latest timestamp (including ripple/highlight/dropdown tails)
// present in the timeline.
func (tl *PointerTimeline) LastEventMS() int64 {
	if tl == nil {
		return 0
	}
	var last int64
	for _, seg := range tl.Segments {
		if seg.EndMS > last {
			last = seg.EndMS
		}
	}
	for _, c := range tl.Clicks {
		dur := c.DurationMS
		if dur <= 0 {
			dur = 420
		}
		if end := c.AtMS + dur; end > last {
			last = end
		}
	}
	for _, h := range tl.Highlights {
		end := h.EndMS
		if end <= h.StartMS {
			end = h.StartMS + 380
		}
		if end > last {
			last = end
		}
	}
	for _, d := range tl.Dropdowns {
		end := d.CloseMS
		if end < d.OpenMS {
			end = d.OpenMS
		}
		end += int64(dropdownCloseFadeMS)
		if end > last {
			last = end
		}
	}
	return last
}

// CompositePointerFrame draws active highlights, open native <select> popovers,
// expanding click ripples, and the anti-aliased cursor sprite directly onto dst.
func CompositePointerFrame(dst *image.RGBA, state CursorState, accent color.RGBA) {
	CompositePointerFrameWithOptions(dst, state, PointerCompositeOptions{
		Accent: accent,
	})
}

// CompositePointerFrameWithOptions draws active highlights, open native
// <select> popovers, expanding click ripples, and the scaled anti-aliased
// cursor sprite onto dst using themed accent, font, and cursor scale options.
func CompositePointerFrameWithOptions(dst *image.RGBA, state CursorState, opts PointerCompositeOptions) {
	if dst == nil {
		return
	}
	accent := opts.Accent
	if accent.A == 0 {
		accent = color.RGBA{R: 99, G: 102, B: 241, A: 255}
	}

	// 1. Target element highlight boxes.
	for _, hl := range state.Highlights {
		drawHighlightBox(dst, hl.Box, accent, hl.Alpha)
	}

	// 2. Native <select> dropdown menus (below click ripples and cursor).
	for _, dd := range state.Dropdowns {
		drawDropdownPopover(dst, dd, accent, opts.FontPath)
	}

	// 3. Click ripples.
	for _, rip := range state.Ripples {
		drawClickRipple(dst, rip.X, rip.Y, rip.Progress, accent)
	}

	// 4. Cursor sprite.
	if state.Visible && state.Opacity > 0.01 {
		sprite := getCursorSprite(state.Style, state.Pressed, opts.CursorScale)
		if sprite != nil && sprite.img != nil {
			dx := int(math.Round(state.X)) - sprite.hotX
			dy := int(math.Round(state.Y)) - sprite.hotY
			blitRGBAOpacity(dst, sprite.img, dx, dy, clamp01(state.Opacity))
		}
	}
}

func clampDropdownFontSize(sz float64) float64 {
	if sz <= 0 || math.IsNaN(sz) || math.IsInf(sz, 0) {
		return 14.0
	}
	if sz < 11.0 {
		return 11.0
	}
	if sz > 22.0 {
		return 22.0
	}
	return sz
}

func scaleColorAlpha(c color.RGBA, factor float64) color.RGBA {
	return color.RGBA{
		R: c.R,
		G: c.G,
		B: c.B,
		A: uint8(math.Round(float64(c.A) * clamp01(factor))),
	}
}

func dropdownAccentText(accent color.RGBA, dark bool) color.RGBA {
	if dark {
		return lerpRGBA(accent, color.RGBA{R: 255, G: 255, B: 255, A: 255}, 0.35)
	}
	return color.RGBA{
		R: clampByte(float64(accent.R) * 0.72),
		G: clampByte(float64(accent.G) * 0.72),
		B: clampByte(float64(accent.B) * 0.82),
		A: 255,
	}
}

func drawDropdownPopover(dst *image.RGBA, dd ActiveDropdown, accent color.RGBA, fontPath string) {
	alpha := clamp01(dd.OpenProgress)
	if alpha <= 0.01 || len(dd.Options) == 0 {
		return
	}
	b := dst.Bounds()
	layout := ComputeDropdownLayout(b.Dx(), b.Dy(), dd.Anchor, dd.Options, dd.TargetIndex)
	if layout.VisibleCount == 0 {
		return
	}

	// Subtle vertical slide (+4px -> 0 when below anchor, -4px -> 0 when above).
	slideY := (1.0 - alpha) * 4.0
	if layout.OpenAbove {
		slideY = -slideY
	}

	mx := int(math.Round(layout.Menu.X))
	my := int(math.Round(layout.Menu.Y + slideY))
	mw := int(math.Round(layout.Menu.W))
	mh := int(math.Round(layout.Menu.H))
	const cardRad = 8

	// Multi-radius soft drop shadow + themed surface palette.
	var bgCol, borderCol, textCol, disabledCol, hoverFillCol, hoverTextCol, checkCol, scrollCol color.RGBA
	if dd.Dark {
		drawSoftShadow(dst, mx, my, mw, mh, cardRad, 18, 6, uint8(math.Round(115*alpha)))
		drawSoftShadow(dst, mx, my, mw, mh, cardRad, 5, 2, uint8(math.Round(65*alpha)))
		bgCol = scaleColorAlpha(color.RGBA{R: 30, G: 41, B: 59, A: 255}, alpha)
		borderCol = scaleColorAlpha(color.RGBA{R: 51, G: 65, B: 85, A: 255}, alpha)
		textCol = scaleColorAlpha(color.RGBA{R: 248, G: 250, B: 252, A: 255}, alpha)
		disabledCol = scaleColorAlpha(color.RGBA{R: 100, G: 116, B: 139, A: 255}, alpha)
		hoverFillCol = scaleColorAlpha(color.RGBA{R: accent.R, G: accent.G, B: accent.B, A: 62}, alpha)
		hoverTextCol = scaleColorAlpha(color.RGBA{R: 255, G: 255, B: 255, A: 255}, alpha)
		checkCol = scaleColorAlpha(dropdownAccentText(accent, true), alpha)
		scrollCol = scaleColorAlpha(color.RGBA{R: 148, G: 163, B: 184, A: 115}, alpha)
	} else {
		drawSoftShadow(dst, mx, my, mw, mh, cardRad, 16, 6, uint8(math.Round(42*alpha)))
		drawSoftShadow(dst, mx, my, mw, mh, cardRad, 5, 2, uint8(math.Round(28*alpha)))
		bgCol = scaleColorAlpha(color.RGBA{R: 255, G: 255, B: 255, A: 255}, alpha)
		borderCol = scaleColorAlpha(color.RGBA{R: 203, G: 213, B: 225, A: 255}, alpha)
		textCol = scaleColorAlpha(color.RGBA{R: 15, G: 23, B: 42, A: 255}, alpha)
		disabledCol = scaleColorAlpha(color.RGBA{R: 148, G: 163, B: 184, A: 255}, alpha)
		hoverFillCol = scaleColorAlpha(color.RGBA{R: accent.R, G: accent.G, B: accent.B, A: 36}, alpha)
		hoverTextCol = scaleColorAlpha(dropdownAccentText(accent, false), alpha)
		checkCol = scaleColorAlpha(dropdownAccentText(accent, false), alpha)
		scrollCol = scaleColorAlpha(color.RGBA{R: 148, G: 163, B: 184, A: 145}, alpha)
	}

	drawRoundedRect(dst, mx, my, mw, mh, cardRad, bgCol)
	drawRoundedRectOutline(dst, mx, my, mw, mh, cardRad, borderCol)

	hasScroll := len(dd.Options) > layout.VisibleCount
	scrollReserve := 0
	if hasScroll {
		scrollReserve = 6
	}

	fontSize := clampDropdownFontSize(dd.FontSize)
	face := mustGetFace(fontPath, fontRoleSystemUI, fontSize)

	for i, row := range layout.RowRects {
		origIdx := layout.WindowStart + i
		if origIdx < 0 || origIdx >= len(dd.Options) {
			continue
		}
		opt := dd.Options[origIdx]
		rx := int(math.Round(row.X))
		ry := int(math.Round(row.Y + slideY))
		rw := max(1, int(math.Round(row.W))-scrollReserve)
		rh := max(1, int(math.Round(row.H)))

		isHovered := origIdx == dd.HoverIndex && !opt.Disabled
		isSelected := opt.Selected
		if dd.Closing && dd.TargetIndex >= 0 && dd.TargetIndex < len(dd.Options) {
			isSelected = origIdx == dd.TargetIndex
		}

		if isHovered {
			drawRoundedRect(dst, rx, ry+1, rw, max(1, rh-2), 6, hoverFillCol)
		}

		col := textCol
		if opt.Disabled {
			col = disabledCol
		} else if isHovered {
			col = hoverTextCol
		}

		textPadL := 11
		checkReserve := 26
		maxTextW := max(16, rw-textPadL-checkReserve)
		label := face.truncate(opt.Label, maxTextW)
		textX := rx + textPadL
		face.drawCenteredInBox(dst, textX, ry, rh, label, col)

		if isSelected {
			checkCX := float64(rx+rw) - 14.5
			checkCY := float64(ry) + float64(rh)*0.5
			drawCheckmark(dst, checkCX, checkCY, checkCol)
		}
	}

	// Subtle scrollbar thumb when more options exist than the visible window.
	if hasScroll {
		trackTop := my + int(dropdownPadY) + 2
		trackH := max(12, mh-2*int(dropdownPadY)-4)
		thumbH := max(16, int(math.Round(float64(trackH)*float64(layout.VisibleCount)/float64(len(dd.Options)))))
		maxOffset := len(dd.Options) - layout.VisibleCount
		thumbY := trackTop
		if maxOffset > 0 {
			thumbY = trackTop + int(math.Round(float64(trackH-thumbH)*float64(layout.WindowStart)/float64(maxOffset)))
		}
		drawRoundedRect(dst, mx+mw-6, thumbY, 3, thumbH, 2, scrollCol)
	}
}

func drawCheckmark(dst *image.RGBA, cx, cy float64, c color.RGBA) {
	if c.A == 0 {
		return
	}
	ax, ay := cx-4.2, cy+0.3
	bx, by := cx-1.3, cy+3.3
	ex, ey := cx+4.4, cy-3.1
	const strokeR = 1.1

	b := dst.Bounds()
	minX := max(b.Min.X, int(math.Floor(cx-7)))
	maxX := min(b.Max.X-1, int(math.Ceil(cx+7)))
	minY := max(b.Min.Y, int(math.Floor(cy-6)))
	maxY := min(b.Max.Y-1, int(math.Ceil(cy+6)))
	if minX > maxX || minY > maxY {
		return
	}
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d1 := sdfCapsule(fx, fy, ax, ay, bx, by, strokeR)
			d2 := sdfCapsule(fx, fy, bx, by, ex, ey, strokeR)
			d := math.Min(d1, d2)
			if d < 0.6 {
				cov := 1 - smoothstep(-0.45, 0.55, d)
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(dst, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

func drawHighlightBox(dst *image.RGBA, box Rect, accent color.RGBA, alpha float64) {
	if alpha <= 0.01 || box.W <= 0 || box.H <= 0 {
		return
	}
	pad := 3.0
	x := box.X - pad
	y := box.Y - pad
	w := box.W + pad*2
	h := box.H + pad*2
	rad := math.Min(10, math.Min(w, h)*0.25)

	// Clamp iteration bounds tightly around the box.
	b := dst.Bounds()
	minX := max(b.Min.X, int(math.Floor(x-4)))
	maxX := min(b.Max.X-1, int(math.Ceil(x+w+4)))
	minY := max(b.Min.Y, int(math.Floor(y-4)))
	maxY := min(b.Max.Y-1, int(math.Ceil(y+h+4)))
	if minX > maxX || minY > maxY {
		return
	}

	cx := x + w*0.5
	cy := y + h*0.5
	halfW := w * 0.5
	halfH := h * 0.5

	fillA := alpha * 0.11
	borderA := alpha * 0.72
	glowA := alpha * 0.24

	for py := minY; py <= maxY; py++ {
		for px := minX; px <= maxX; px++ {
			d := sdfRoundedRect(float64(px)+0.5-cx, float64(py)+0.5-cy, halfW, halfH, rad)
			var cov float64
			switch {
			case d < -1.5:
				cov = fillA
			case d <= 0.75:
				// Crisp 2px anti-aliased border ring.
				inner := smoothstep(-2.0, -1.0, d)
				outer := 1 - smoothstep(0.0, 1.0, d)
				ring := inner * outer
				cov = math.Max(fillA*(1-smoothstep(-1.5, 0.5, d)), borderA*ring)
			case d < 3.5:
				// Soft outer halo.
				t := 1 - (d-0.75)/2.75
				cov = glowA * t * t
			default:
				continue
			}
			a := uint8(math.Round(clamp01(cov) * 255))
			if a > 0 {
				blendPixel(dst, px, py, color.RGBA{R: accent.R, G: accent.G, B: accent.B, A: a})
			}
		}
	}
}

func drawClickRipple(dst *image.RGBA, cx, cy, progress float64, accent color.RGBA) {
	p := clamp01(progress)
	inv := 1 - p
	if inv <= 0.01 {
		return
	}
	easeOut := 1 - inv*inv*inv
	ringR := 5.0 + easeOut*26.0
	ringHalfW := 1.45 - 0.35*p
	innerR := 3.0 + easeOut*14.0

	ringAlpha := inv * 0.88
	innerAlpha := inv * inv * 0.28
	highlightAlpha := inv * 0.45

	maxR := ringR + ringHalfW + 3.0
	b := dst.Bounds()
	minX := max(b.Min.X, int(math.Floor(cx-maxR)))
	maxX := min(b.Max.X-1, int(math.Ceil(cx+maxR)))
	minY := max(b.Min.Y, int(math.Floor(cy-maxR)))
	maxY := min(b.Max.Y-1, int(math.Ceil(cy+maxR)))
	if minX > maxX || minY > maxY {
		return
	}

	for py := minY; py <= maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px <= maxX; px++ {
			dx := float64(px) + 0.5 - cx
			dist := math.Hypot(dx, dy)
			if dist > maxR {
				continue
			}

			// Soft inner pulse disc.
			if dist < innerR+1.0 {
				discCov := 1 - smoothstep(innerR-0.8, innerR+0.8, dist)
				if discCov > 0.01 {
					a := uint8(math.Round(clamp01(discCov*innerAlpha) * 255))
					if a > 0 {
						blendPixel(dst, px, py, color.RGBA{R: accent.R, G: accent.G, B: accent.B, A: a})
					}
				}
			}

			// Expanding outer ring.
			ringDist := math.Abs(dist - ringR)
			if ringDist < ringHalfW+1.2 {
				ringCov := 1 - smoothstep(ringHalfW-0.5, ringHalfW+0.9, ringDist)
				if ringCov > 0.01 {
					a := uint8(math.Round(clamp01(ringCov*ringAlpha) * 255))
					if a > 0 {
						blendPixel(dst, px, py, color.RGBA{R: accent.R, G: accent.G, B: accent.B, A: a})
					}
				}
			}

			// Subtle white inner-edge highlight for high contrast on dark surfaces.
			hlDist := math.Abs(dist - (ringR - ringHalfW - 0.6))
			if hlDist < 1.1 {
				hlCov := 1 - smoothstep(0.1, 1.0, hlDist)
				if hlCov > 0.01 {
					a := uint8(math.Round(clamp01(hlCov*highlightAlpha) * 255))
					if a > 0 {
						blendPixel(dst, px, py, color.RGBA{R: 255, G: 255, B: 255, A: a})
					}
				}
			}
		}
	}
}

type cursorSprite struct {
	img  *image.RGBA
	hotX int
	hotY int
}

type cursorSpriteKey struct {
	style   PointerStyle
	pressed bool
	scaleQ  int // quantized in 0.05 increments (10..40)
}

var (
	cursorSpritesMu sync.RWMutex
	cursorSprites   = map[cursorSpriteKey]*cursorSprite{}
)

func getCursorSprite(style PointerStyle, pressed bool, cursorScale float64) *cursorSprite {
	if style != PointerHand && style != PointerText {
		style = PointerArrow
	}
	clamped := clampCursorScale(cursorScale)
	scaleQ := int(math.Round(clamped * 20))
	key := cursorSpriteKey{style: style, pressed: pressed, scaleQ: scaleQ}

	cursorSpritesMu.RLock()
	sp, ok := cursorSprites[key]
	cursorSpritesMu.RUnlock()
	if ok {
		return sp
	}

	effectiveScale := float64(scaleQ) / 20.0
	renderScale := effectiveScale
	if pressed {
		renderScale *= 0.88
	}

	switch style {
	case PointerHand:
		sp = renderHandSprite(renderScale)
	case PointerText:
		sp = renderTextSprite(renderScale)
	default:
		sp = renderArrowSprite(renderScale)
	}

	cursorSpritesMu.Lock()
	if existing, exists := cursorSprites[key]; exists {
		cursorSpritesMu.Unlock()
		return existing
	}
	cursorSprites[key] = sp
	cursorSpritesMu.Unlock()
	return sp
}

const (
	spriteLogicalSize = 44
	spriteSS          = 4
)

func spriteCanvasSize(scale float64) int {
	sz := int(math.Ceil(float64(spriteLogicalSize) * math.Max(1.0, scale)))
	if sz%2 != 0 {
		sz++
	}
	return sz
}

var arrowPolyPoints = [][2]float64{
	{0.0, 0.0},
	{0.0, 21.0},
	{5.1, 16.3},
	{8.8, 23.8},
	{11.9, 22.3},
	{8.2, 14.9},
	{15.1, 14.6},
}

func renderArrowSprite(scale float64) *cursorSprite {
	size := spriteCanvasSize(scale)
	hotScale := math.Max(1.0, scale)
	hotX := int(math.Round(10 * hotScale))
	hotY := int(math.Round(7 * hotScale))
	scaled := make([][2]float64, len(arrowPolyPoints))
	for i, pt := range arrowPolyPoints {
		scaled[i] = [2]float64{pt[0] * scale, pt[1] * scale}
	}

	dark := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	shadowCol := color.RGBA{R: 2, G: 6, B: 23, A: 255}
	shadowSpread := 3.4 * math.Max(0.8, scale)

	img := renderSupersampledSprite(size, spriteSS, func(lx, ly float64) color.RGBA {
		rx := lx - float64(hotX)
		ry := ly - float64(hotY)

		var out color.RGBA
		// Soft drop shadow.
		sd := polySDF(rx-1.4*scale, ry-2.2*scale, scaled)
		if sd < shadowSpread {
			var sa float64
			if sd <= 0 {
				sa = 0.34
			} else {
				t := 1 - sd/shadowSpread
				sa = 0.34 * t * t
			}
			out = color.RGBA{R: shadowCol.R, G: shadowCol.G, B: shadowCol.B, A: uint8(math.Round(sa * 255))}
		}

		// White halo border + dark fill.
		d := polySDF(rx, ry, scaled)
		borderW := 1.75 * scale
		if d <= borderW+0.35 {
			cov := 1 - smoothstep(borderW-0.35, borderW+0.35, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: white.R, G: white.G, B: white.B, A: uint8(math.Round(cov * 255))})
			}
		}
		if d <= 0.35 {
			cov := 1 - smoothstep(-0.35, 0.35, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: dark.R, G: dark.G, B: dark.B, A: uint8(math.Round(cov * 255))})
			}
		}
		return out
	})
	return &cursorSprite{img: img, hotX: hotX, hotY: hotY}
}

func renderHandSprite(scale float64) *cursorSprite {
	size := spriteCanvasSize(scale)
	hotScale := math.Max(1.0, scale)
	hotX := int(math.Round(17 * hotScale))
	hotY := int(math.Round(7 * hotScale))
	dark := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	crease := color.RGBA{R: 148, G: 163, B: 184, A: 200}
	shadowCol := color.RGBA{R: 2, G: 6, B: 23, A: 255}
	shadowSpread := 3.4 * math.Max(0.8, scale)

	handSDF := func(x, y float64) float64 {
		x /= scale
		y /= scale
		// Index finger pointing up at (0, 0).
		d := sdfCapsule(x, y, 0.0, 2.0, 0.0, 13.5, 2.15)
		// Curled middle, ring, pinky fingers.
		d = math.Min(d, sdfCapsule(x, y, 4.1, 8.3, 4.1, 14.0, 2.05))
		d = math.Min(d, sdfCapsule(x, y, 7.9, 9.4, 7.9, 14.5, 1.95))
		d = math.Min(d, sdfCapsule(x, y, 11.4, 11.2, 11.4, 15.5, 1.80))
		// Thumb angled on the left.
		d = math.Min(d, sdfCapsule(x, y, -5.2, 12.2, -1.6, 16.5, 2.05))
		// Rounded palm body.
		d = math.Min(d, sdfRoundedRect(x-4.2, y-16.4, 8.0, 5.2, 4.2))
		return d * scale
	}

	img := renderSupersampledSprite(size, spriteSS, func(lx, ly float64) color.RGBA {
		rx := lx - float64(hotX)
		ry := ly - float64(hotY)

		var out color.RGBA
		sd := handSDF(rx-1.4*scale, ry-2.2*scale)
		if sd < shadowSpread {
			var sa float64
			if sd <= 0 {
				sa = 0.34
			} else {
				t := 1 - sd/shadowSpread
				sa = 0.34 * t * t
			}
			out = color.RGBA{R: shadowCol.R, G: shadowCol.G, B: shadowCol.B, A: uint8(math.Round(sa * 255))}
		}

		d := handSDF(rx, ry)
		outlineW := 1.55 * scale
		if d <= outlineW+0.35 {
			cov := 1 - smoothstep(outlineW-0.35, outlineW+0.35, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: dark.R, G: dark.G, B: dark.B, A: uint8(math.Round(cov * 255))})
			}
		}
		if d <= 0.3 {
			cov := 1 - smoothstep(-0.3, 0.3, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: white.R, G: white.G, B: white.B, A: uint8(math.Round(cov * 255))})
			}
			// Subtle vertical knuckle creases separating the curled fingers.
			ux, uy := rx/scale, ry/scale
			c1 := sdfCapsule(ux, uy, 2.1, 9.8, 2.1, 14.0, 0.32)
			c2 := sdfCapsule(ux, uy, 6.0, 10.6, 6.0, 14.4, 0.32)
			c3 := sdfCapsule(ux, uy, 9.7, 11.8, 9.7, 14.8, 0.32)
			cd := math.Min(c1, math.Min(c2, c3)) * scale
			if cd < 0.45 && d < -0.5 {
				cc := 1 - smoothstep(-0.2, 0.45, cd)
				out = overRGBA(out, color.RGBA{R: crease.R, G: crease.G, B: crease.B, A: uint8(math.Round(cc * float64(crease.A)))})
			}
		}
		return out
	})
	return &cursorSprite{img: img, hotX: hotX, hotY: hotY}
}

func renderTextSprite(scale float64) *cursorSprite {
	size := spriteCanvasSize(scale)
	hotX := size / 2
	hotY := size / 2
	dark := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	shadowCol := color.RGBA{R: 2, G: 6, B: 23, A: 255}
	shadowSpread := 3.0 * math.Max(0.8, scale)

	ibeamSDF := func(x, y float64) float64 {
		x /= scale
		y /= scale
		stem := sdfCapsule(x, y, 0, -9.2, 0, 9.2, 0.95)
		topBar := sdfCapsule(x, y, -3.8, -9.4, 3.8, -9.4, 0.90)
		botBar := sdfCapsule(x, y, -3.8, 9.4, 3.8, 9.4, 0.90)
		return math.Min(stem, math.Min(topBar, botBar)) * scale
	}

	img := renderSupersampledSprite(size, spriteSS, func(lx, ly float64) color.RGBA {
		rx := lx - float64(hotX)
		ry := ly - float64(hotY)

		var out color.RGBA
		sd := ibeamSDF(rx-1.0*scale, ry-1.6*scale)
		if sd < shadowSpread {
			var sa float64
			if sd <= 0 {
				sa = 0.28
			} else {
				t := 1 - sd/shadowSpread
				sa = 0.28 * t * t
			}
			out = color.RGBA{R: shadowCol.R, G: shadowCol.G, B: shadowCol.B, A: uint8(math.Round(sa * 255))}
		}

		d := ibeamSDF(rx, ry)
		haloW := 1.45 * scale
		if d <= haloW+0.35 {
			cov := 1 - smoothstep(haloW-0.35, haloW+0.35, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: white.R, G: white.G, B: white.B, A: uint8(math.Round(cov * 255))})
			}
		}
		if d <= 0.3 {
			cov := 1 - smoothstep(-0.3, 0.3, d)
			if cov > 0 {
				out = overRGBA(out, color.RGBA{R: dark.R, G: dark.G, B: dark.B, A: uint8(math.Round(cov * 255))})
			}
		}
		return out
	})
	return &cursorSprite{img: img, hotX: hotX, hotY: hotY}
}

func renderSupersampledSprite(size, ss int, sample func(lx, ly float64) color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	invSS := 1.0 / float64(ss)
	samples := float64(ss * ss)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var sumR, sumG, sumB, sumA float64
			for sy := 0; sy < ss; sy++ {
				ly := float64(py) + (float64(sy)+0.5)*invSS
				for sx := 0; sx < ss; sx++ {
					lx := float64(px) + (float64(sx)+0.5)*invSS
					c := sample(lx, ly)
					a := float64(c.A) / 255.0
					sumR += float64(c.R) * a
					sumG += float64(c.G) * a
					sumB += float64(c.B) * a
					sumA += a
				}
			}
			avgA := sumA / samples
			if avgA <= 0.002 {
				continue
			}
			r := clampByte(sumR / sumA)
			g := clampByte(sumG / sumA)
			b := clampByte(sumB / sumA)
			a := clampByte(avgA * 255.0)
			img.SetRGBA(px, py, color.RGBA{R: r, G: g, B: b, A: a})
		}
	}
	return img
}

func blitRGBAOpacity(dst, src *image.RGBA, offX, offY int, opacity float64) {
	if opacity <= 0.01 {
		return
	}
	db := dst.Bounds()
	sb := src.Bounds()
	op := uint32(math.Round(clamp01(opacity) * 255))

	for sy := sb.Min.Y; sy < sb.Max.Y; sy++ {
		dy := offY + (sy - sb.Min.Y)
		if dy < db.Min.Y || dy >= db.Max.Y {
			continue
		}
		for sx := sb.Min.X; sx < sb.Max.X; sx++ {
			dx := offX + (sx - sb.Min.X)
			if dx < db.Min.X || dx >= db.Max.X {
				continue
			}
			sc := src.RGBAAt(sx, sy)
			if sc.A == 0 {
				continue
			}
			sa := (uint32(sc.A) * op) / 255
			if sa == 0 {
				continue
			}
			if sa == 255 {
				dst.SetRGBA(dx, dy, color.RGBA{R: sc.R, G: sc.G, B: sc.B, A: 255})
				continue
			}
			blendPixel(dst, dx, dy, color.RGBA{R: sc.R, G: sc.G, B: sc.B, A: uint8(sa)})
		}
	}
}

func overRGBA(dst, src color.RGBA) color.RGBA {
	if src.A == 255 {
		return src
	}
	if src.A == 0 {
		return dst
	}
	sa := uint32(src.A)
	da := uint32(dst.A)
	invSA := 255 - sa
	outA := sa + (da*invSA)/255
	if outA == 0 {
		return color.RGBA{}
	}
	r := (uint32(src.R)*sa + uint32(dst.R)*da*invSA/255) / outA
	g := (uint32(src.G)*sa + uint32(dst.G)*da*invSA/255) / outA
	b := (uint32(src.B)*sa + uint32(dst.B)*da*invSA/255) / outA
	return color.RGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: uint8(outA)}
}

func polySDF(px, py float64, pts [][2]float64) float64 {
	n := len(pts)
	if n == 0 {
		return 1e9
	}
	minDist := 1e9
	inside := false
	j := n - 1
	for i := 0; i < n; i++ {
		ax, ay := pts[j][0], pts[j][1]
		bx, by := pts[i][0], pts[i][1]
		if d := distPointToSegment(px, py, ax, ay, bx, by); d < minDist {
			minDist = d
		}
		if ((ay > py) != (by > py)) && (px < (bx-ax)*(py-ay)/(by-ay)+ax) {
			inside = !inside
		}
		j = i
	}
	if inside {
		return -minDist
	}
	return minDist
}

func distPointToSegment(px, py, ax, ay, bx, by float64) float64 {
	vx := bx - ax
	vy := by - ay
	wx := px - ax
	wy := py - ay
	l2 := vx*vx + vy*vy
	if l2 <= 1e-12 {
		return math.Hypot(wx, wy)
	}
	t := clamp01((wx*vx + wy*vy) / l2)
	projX := ax + t*vx
	projY := ay + t*vy
	return math.Hypot(px-projX, py-projY)
}

func sdfCapsule(px, py, ax, ay, bx, by, r float64) float64 {
	return distPointToSegment(px, py, ax, ay, bx, by) - r
}

func sdfRoundedRect(dx, dy, halfW, halfH, r float64) float64 {
	if r > halfW {
		r = halfW
	}
	if r > halfH {
		r = halfH
	}
	qx := math.Abs(dx) - (halfW - r)
	qy := math.Abs(dy) - (halfH - r)
	outD := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inD := math.Min(math.Max(qx, qy), 0)
	return outD + inD - r
}

func smoothstep(edge0, edge1, x float64) float64 {
	if edge1 <= edge0 {
		if x < edge0 {
			return 0
		}
		return 1
	}
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3 - 2*t)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}
