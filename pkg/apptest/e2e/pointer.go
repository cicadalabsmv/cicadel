package e2e

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

type pointerState struct {
	mu      sync.Mutex
	x       float64
	y       float64
	visible bool
	style   video.PointerStyle
}

func (p *Page) isRecording() bool {
	return p.getRecorder() != nil
}

func (p *Page) activePacing() Pacing {
	if !p.isRecording() {
		return Pacing{}
	}
	return PacingForProfile(p.suite.opts.Video.Profile)
}

func (p *Page) slowMoDelay() time.Duration {
	if !p.isRecording() {
		return 0
	}
	d := p.suite.opts.Video.SlowMo
	if d < 0 {
		return 0
	}
	if d > maxBeatDuration {
		return maxBeatDuration
	}
	return d
}

func (p *Page) pointerStartPos() (float64, float64) {
	vp := p.viewport.normalized()
	x := math.Min(220, float64(vp.Width)*0.24)
	y := math.Min(160, float64(vp.Height)*0.20)
	if x < 24 {
		x = 24
	}
	if y < 24 {
		y = 24
	}
	return x, y
}

func normalizePointerStyle(s video.PointerStyle, fallback video.PointerStyle) video.PointerStyle {
	switch s {
	case video.PointerArrow, video.PointerHand, video.PointerText:
		return s
	default:
		if fallback != "" {
			return fallback
		}
		return video.PointerArrow
	}
}

// glideTo smoothly moves the pointer from its current location to (tx, ty)
// along a subtle quadratic-Bezier arc with cubic ease-in-out timing. When the
// underlying BrowserPage implements MouseMover, real CDP mouseMoved events are
// dispatched at ~30Hz so native CSS :hover states and tooltips activate.
// No-op when recording is disabled.
func (p *Page) glideTo(ctx context.Context, tx, ty float64, style video.PointerStyle) error {
	return p.glideToWithMove(ctx, tx, ty, style, true)
}

func (p *Page) glideToWithMove(ctx context.Context, tx, ty float64, style video.PointerStyle, dispatchBrowserMove bool) error {
	rec := p.getRecorder()
	if rec == nil {
		return nil
	}
	style = normalizePointerStyle(style, video.PointerArrow)

	p.pointer.mu.Lock()
	fx, fy := p.pointer.x, p.pointer.y
	if !p.pointer.visible {
		fx, fy = p.pointerStartPos()
		p.pointer.visible = true
	}
	p.pointer.style = style
	p.pointer.mu.Unlock()

	pacing := p.activePacing()
	mover, hasMover := p.browser.(MouseMover)
	sendMove := dispatchBrowserMove && hasMover

	// Fast profile: zero artificial glide delay, still snap cursor & dispatch hover.
	if pacing.MaxMove <= 0 {
		now := time.Now()
		if sendMove {
			_ = mover.MoveMouse(ctx, tx, ty)
		}
		rec.RecordCursorSegment(now, now, tx, ty, tx, ty, tx, ty, style)
		p.pointer.mu.Lock()
		p.pointer.x = tx
		p.pointer.y = ty
		p.pointer.visible = true
		p.pointer.style = style
		p.pointer.mu.Unlock()
		return nil
	}

	dist := math.Hypot(tx-fx, ty-fy)
	var dur time.Duration
	if dist < 4 {
		dur = min(60*time.Millisecond, pacing.MinMove/3)
	} else {
		ratio := math.Min(1.0, dist/720.0)
		dur = pacing.MinMove + time.Duration(float64(pacing.MaxMove-pacing.MinMove)*ratio)
	}

	cx, cy := video.ComputeBezierControlPoint(fx, fy, tx, ty)
	startAt := time.Now()

	const stepInterval = 33 * time.Millisecond
	deadline := startAt.Add(dur)
	for {
		now := time.Now()
		if !now.Before(deadline) {
			break
		}
		rawT := float64(now.Sub(startAt)) / float64(dur)
		u := video.CubicEaseInOut(rawT)
		x, y := video.EvalQuadBezier(fx, fy, cx, cy, tx, ty, u)
		if sendMove {
			_ = mover.MoveMouse(ctx, x, y)
		}
		rem := time.Until(deadline)
		sleepFor := min(stepInterval, rem)
		if sleepFor > 0 {
			if !sleepCtx(ctx, sleepFor) {
				break
			}
		}
	}

	if sendMove {
		_ = mover.MoveMouse(ctx, tx, ty)
	}
	endAt := time.Now()
	rec.RecordCursorSegment(startAt, endAt, fx, fy, cx, cy, tx, ty, style)

	p.pointer.mu.Lock()
	p.pointer.x = tx
	p.pointer.y = ty
	p.pointer.visible = true
	p.pointer.style = style
	p.pointer.mu.Unlock()
	return nil
}

type selectOptionProbe struct {
	Label    string `json:"label"`
	Value    string `json:"value"`
	Selected bool   `json:"selected"`
	Disabled bool   `json:"disabled"`
}

type selectDropdownInfo struct {
	Box          video.Rect
	CenterX      float64
	CenterY      float64
	Options      []video.DropdownOption
	TargetIndex  int
	MatchedValue string
	Dark         bool
	FontSize     float64
}

func toVideoDropdownOptions(opts []selectOptionProbe) []video.DropdownOption {
	out := make([]video.DropdownOption, len(opts))
	for i, o := range opts {
		out[i] = video.DropdownOption{
			Label:    o.Label,
			Selected: o.Selected,
			Disabled: o.Disabled,
		}
	}
	return out
}

// selectDropdown choreographs opening a native <select> dropdown in recorded
// videos without triggering Chrome's hidden OS popup widget: glides to the
// control, focuses it with a click ripple, pops open the composited menu,
// glides down to the target option row (suppressing underlying page mousemove
// hovers), clicks the option, applies the DOM change, and lets the menu close.
func (p *Page) selectDropdown(
	ctx context.Context,
	info selectDropdownInfo,
	focusEl func() error,
	applyVal func(matchedValue string) error,
) error {
	rec := p.getRecorder()
	if rec == nil || len(info.Options) == 0 || info.TargetIndex < 0 || info.TargetIndex >= len(info.Options) || info.Box.W <= 0 || info.Box.H <= 0 {
		if applyVal != nil {
			return applyVal(info.MatchedValue)
		}
		return nil
	}

	pacing := p.activePacing()

	// 1. Glide to <select> center with real mouse moves so CSS :hover activates.
	if err := p.glideTo(ctx, info.CenterX, info.CenterY, video.PointerHand); err != nil {
		return err
	}
	if pacing.HoverDelay > 0 {
		sleepCtx(ctx, pacing.HoverDelay)
	}

	// 2. Focus <select> via DOM (activates :focus ring without opening OS widget)
	// and record target highlight + click ripple.
	if focusEl != nil {
		_ = focusEl()
	}
	hlStart := time.Now()
	rec.RecordHighlight(hlStart, hlStart.Add(380*time.Millisecond), info.Box)

	pressAt := time.Now()
	if pacing.PressDuration > 0 {
		sleepCtx(ctx, pacing.PressDuration)
	}
	releaseAt := time.Now()
	if !releaseAt.After(pressAt) {
		releaseAt = pressAt.Add(75 * time.Millisecond)
	}
	rec.RecordClick(pressAt, releaseAt, info.CenterX, info.CenterY)

	// 3. Compute exact rendered dropdown layout and mark open time.
	vp := p.viewport.normalized()
	layout := video.ComputeDropdownLayout(vp.Width, vp.Height, info.Box, info.Options, info.TargetIndex)
	openAt := time.Now()

	// 4. Pause briefly so the viewer sees the menu pop open.
	if pacing.DropdownOpenDelay > 0 {
		sleepCtx(ctx, pacing.DropdownOpenDelay)
	}

	// 5. Glide smoothly to the target option row without dispatching page
	// mousemove events underneath the floating popup.
	targetX, targetY := layout.TargetRowCenter()
	if err := p.glideToWithMove(ctx, targetX, targetY, video.PointerHand, false); err != nil {
		return err
	}

	// 6. Hover briefly on the chosen option so the highlight pill reads clearly.
	if pacing.DropdownHoverDelay > 0 {
		sleepCtx(ctx, pacing.DropdownHoverDelay)
	}

	// 7. Record visual click ripple on the target option, apply DOM selection,
	// and record the dropdown event.
	optPressAt := time.Now()
	if pacing.PressDuration > 0 {
		sleepCtx(ctx, pacing.PressDuration)
	}
	optReleaseAt := time.Now()
	if !optReleaseAt.After(optPressAt) {
		optReleaseAt = optPressAt.Add(75 * time.Millisecond)
	}
	rec.RecordClick(optPressAt, optReleaseAt, targetX, targetY)

	if applyVal != nil {
		if err := applyVal(info.MatchedValue); err != nil {
			return err
		}
	}
	closeAt := time.Now()
	rec.RecordDropdown(openAt, closeAt, info.Box, info.Options, info.TargetIndex, info.Dark, info.FontSize)

	// 8. Pause briefly so the menu fades closed and the new value is clearly visible.
	if dwell := pacing.PostTypeDelay + p.slowMoDelay(); dwell > 0 {
		sleepCtx(ctx, dwell)
	}
	return nil
}

// hoverAtPoint smoothly glides to (tx, ty), records a subtle target highlight,
// and dwells briefly so hover states/tooltips are clearly visible in video.
// When recording is disabled, dispatches a single MoveMouse with 0ms delay.
func (p *Page) hoverAtPoint(ctx context.Context, tx, ty float64, box video.Rect, style video.PointerStyle) error {
	rec := p.getRecorder()
	if rec == nil {
		if mover, ok := p.browser.(MouseMover); ok {
			return mover.MoveMouse(ctx, tx, ty)
		}
		return nil
	}
	pacing := p.activePacing()
	if err := p.glideTo(ctx, tx, ty, normalizePointerStyle(style, video.PointerHand)); err != nil {
		return err
	}
	if box.W > 0 && box.H > 0 {
		hlStart := time.Now()
		rec.RecordHighlight(hlStart, hlStart.Add(380*time.Millisecond), box)
	}
	if dwell := pacing.HoverDelay + p.slowMoDelay(); dwell > 0 {
		sleepCtx(ctx, dwell)
	}
	return nil
}

// clickAtPoint glides to (tx, ty), hovers briefly, highlights box, presses and
// releases with a click ripple, and dwells PostClickDelay + SlowMo. When
// recording is disabled, dispatches browser.ClickAt immediately with 0ms delay.
func (p *Page) clickAtPoint(ctx context.Context, tx, ty float64, box video.Rect, style video.PointerStyle) error {
	if !p.isRecording() {
		return p.browser.ClickAt(ctx, tx, ty)
	}
	pacing := p.activePacing()
	return p.pressPoint(ctx, tx, ty, box, normalizePointerStyle(style, video.PointerHand), pacing.PostClickDelay+p.slowMoDelay())
}

// focusAtPoint glides to an input/select control, shows a crisp click ripple
// and highlight to focus it, and pauses only briefly so typing begins naturally.
func (p *Page) focusAtPoint(ctx context.Context, tx, ty float64, box video.Rect, style video.PointerStyle) error {
	if !p.isRecording() {
		return nil
	}
	pacing := p.activePacing()
	post := time.Duration(0)
	if pacing.PostClickDelay > 0 {
		post = min(65*time.Millisecond, pacing.PostClickDelay)
	}
	return p.pressPoint(ctx, tx, ty, box, normalizePointerStyle(style, video.PointerText), post)
}

func (p *Page) pressPoint(ctx context.Context, tx, ty float64, box video.Rect, style video.PointerStyle, postDelay time.Duration) error {
	rec := p.getRecorder()
	if rec == nil {
		return p.browser.ClickAt(ctx, tx, ty)
	}
	pacing := p.activePacing()

	if err := p.glideTo(ctx, tx, ty, style); err != nil {
		return err
	}
	if pacing.HoverDelay > 0 {
		sleepCtx(ctx, pacing.HoverDelay)
	}
	if box.W > 0 && box.H > 0 {
		hlStart := time.Now()
		rec.RecordHighlight(hlStart, hlStart.Add(380*time.Millisecond), box)
	}

	pressAt := time.Now()
	expectedRelease := pressAt.Add(max(75*time.Millisecond, pacing.PressDuration))
	if mover, ok := p.browser.(MouseMover); ok {
		if err := mover.MouseDown(ctx, tx, ty); err != nil {
			return err
		}
		// Record the click at MouseDown so the ripple begins visibly on the target
		// button before MouseUp can trigger a navigation away from the page.
		clickIdx := rec.RecordClick(pressAt, expectedRelease, tx, ty)
		if pacing.PressDuration > 0 {
			sleepCtx(ctx, pacing.PressDuration)
		}
		releaseAt := time.Now()
		if err := mover.MouseUp(ctx, tx, ty); err != nil {
			return err
		}
		rec.UpdateClickRelease(clickIdx, releaseAt)
	} else {
		rec.RecordClick(pressAt, expectedRelease, tx, ty)
		if err := p.browser.ClickAt(ctx, tx, ty); err != nil {
			return err
		}
	}

	if postDelay > 0 {
		sleepCtx(ctx, postDelay)
	}
	return nil
}

// typeTextProgressive enters value progressively in small chunks/characters
// when recording with an active TypeCharDelay. Returns typed=true if progressive
// typing ran, or typed=false if the caller should perform an instant fill.
func (p *Page) typeTextProgressive(
	ctx context.Context,
	value string,
	canInsertText bool,
	setPartial func(partial string) error,
) (bool, error) {
	pacing := p.activePacing()
	if pacing.TypeCharDelay <= 0 {
		return false, nil
	}
	runes := []rune(value)
	if len(runes) == 0 {
		return true, nil
	}

	chunkSize := 1
	perChunk := pacing.TypeCharDelay
	totalDur := time.Duration(len(runes)) * pacing.TypeCharDelay
	if pacing.MaxFieldType > 0 && totalDur > pacing.MaxFieldType {
		// Smoothly chunk long strings so typing stays snappy and bounded by MaxFieldType.
		targetSteps := max(1, int(pacing.MaxFieldType/(35*time.Millisecond)))
		chunkSize = (len(runes) + targetSteps - 1) / targetSteps
		if chunkSize < 1 {
			chunkSize = 1
		}
		actualSteps := (len(runes) + chunkSize - 1) / chunkSize
		perChunk = pacing.MaxFieldType / time.Duration(max(1, actualSteps))
	}

	_, hasMover := p.browser.(MouseMover)
	useInsert := canInsertText && hasMover

	for i := 0; i < len(runes); i += chunkSize {
		end := min(len(runes), i+chunkSize)
		if useInsert {
			if err := p.browser.InsertText(ctx, string(runes[i:end])); err != nil {
				// Fallback seamlessly to native value setter if InsertText fails.
				useInsert = false
				if setPartial != nil {
					if setErr := setPartial(string(runes[:end])); setErr != nil {
						return true, setErr
					}
				}
			}
		} else if setPartial != nil {
			if err := setPartial(string(runes[:end])); err != nil {
				return true, err
			}
		}
		if end < len(runes) && perChunk > 0 {
			if !sleepCtx(ctx, perChunk) {
				break
			}
		}
	}
	return true, nil
}

func isTextualInputType(inputType string) bool {
	switch strings.ToLower(strings.TrimSpace(inputType)) {
	case "", "text", "email", "search", "url", "tel", "password", "textarea", "contenteditable":
		return true
	default:
		return false
	}
}

func isStructuredInputType(inputType string) bool {
	switch strings.ToLower(strings.TrimSpace(inputType)) {
	case "date", "time", "datetime-local", "month", "week", "color", "range":
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
