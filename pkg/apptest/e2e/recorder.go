package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

type capturedFrame struct {
	path string
	at   time.Time
}

type recordedStep struct {
	at      time.Time
	caption string
}

type recordedSegment struct {
	startAt time.Time
	endAt   time.Time
	fromX   float64
	fromY   float64
	ctrlX   float64
	ctrlY   float64
	toX     float64
	toY     float64
	style   video.PointerStyle
}

type recordedClick struct {
	at        time.Time
	releaseAt time.Time
	x         float64
	y         float64
}

type recordedHighlight struct {
	startAt time.Time
	endAt   time.Time
	box     video.Rect
}

type recordedDropdown struct {
	openAt    time.Time
	closeAt   time.Time
	anchor    video.Rect
	options   []video.DropdownOption
	targetIdx int
	dark      bool
	viewportW int
	viewportH int
	fontSize  float64
}

type clipRecorder struct {
	page          *Page
	fps           int
	profile       VideoProfile
	cursorEnabled bool
	endHold       time.Duration
	crf           int
	theme         video.Theme

	mu             sync.Mutex
	tempDir        string
	started        bool
	stopped        bool
	navigatedToApp bool
	firstFrameAt   time.Time
	startedAt      time.Time
	nextFrameSeq   int
	unsub          func()
	frames         []capturedFrame
	steps          []recordedStep
	segments       []recordedSegment
	clicks         []recordedClick
	highlights     []recordedHighlight
	dropdowns      []recordedDropdown
	navTimes       []time.Time
}

func newClipRecorder(p *Page) *clipRecorder {
	vopts := p.suite.opts.Video
	pacing := PacingForProfile(vopts.Profile)
	fps := vopts.FPS
	if fps <= 0 {
		fps = pacing.FPS
	}
	if fps <= 0 {
		fps = 24
	}
	endHold := pacing.EndHold
	if endHold <= 0 {
		endHold = 500 * time.Millisecond
	}
	crf := pacing.CRF
	if crf <= 0 {
		crf = 21
	}
	profile := vopts.Profile
	if profile == "" {
		profile = VideoProfileReview
	}
	return &clipRecorder{
		page:          p,
		fps:           fps,
		profile:       profile,
		cursorEnabled: vopts.CursorEnabled(),
		endHold:       endHold,
		crf:           crf,
		theme:         vopts.Theme,
	}
}

func (r *clipRecorder) Start(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "cicadel-e2e-frames-*")
	if err != nil {
		return err
	}

	alreadyNavigated := r.page.health != nil && r.page.health.NavigatedToApp()
	r.mu.Lock()
	r.tempDir = dir
	r.started = true
	r.startedAt = time.Now()
	if alreadyNavigated {
		r.navigatedToApp = true
	}
	r.mu.Unlock()

	unsub := r.page.browser.OnEvent(r.handlePageEvent)
	r.mu.Lock()
	r.unsub = unsub
	r.mu.Unlock()

	// When recording begins on an already-loaded page (such as right after
	// defaultLogin), capture an immediate baseline viewport screenshot before
	// fn(page) starts so frames[0].at anchors t=0ms ahead of the first glide.
	if alreadyNavigated {
		r.captureBaselineFrame(ctx)
	}

	if err := r.page.browser.StartScreencast(ctx, r.fps, r.onFrame); err != nil {
		r.mu.Lock()
		u := r.unsub
		r.unsub = nil
		r.mu.Unlock()
		if u != nil {
			u()
		}
		return err
	}
	return nil
}

func (r *clipRecorder) handlePageEvent(ev PageEvent) {
	if ev.Kind == EventFrameNavigated && ev.IsMainFrame && isAppURL(ev.URL) {
		now := time.Now()
		r.mu.Lock()
		if !r.stopped {
			r.navigatedToApp = true
			r.navTimes = append(r.navTimes, now)
		}
		r.mu.Unlock()
	}
}

func (r *clipRecorder) MarkNavigated() {
	r.mu.Lock()
	r.navigatedToApp = true
	r.mu.Unlock()
}

// EnsureFrameSince guarantees that at least one captured frame exists at or
// after since (or any frame if since is zero), falling back to an immediate
// viewport screenshot when screencast has not yet emitted a frame.
func (r *clipRecorder) EnsureFrameSince(ctx context.Context, since time.Time) {
	r.mu.Lock()
	if r.stopped || !r.started || r.tempDir == "" || !r.navigatedToApp {
		r.mu.Unlock()
		return
	}
	hasRecent := false
	if len(r.frames) > 0 {
		if since.IsZero() {
			hasRecent = true
		} else {
			for i := len(r.frames) - 1; i >= 0; i-- {
				if !r.frames[i].at.Before(since) {
					hasRecent = true
					break
				}
			}
		}
	}
	r.mu.Unlock()
	if !hasRecent {
		r.captureBaselineFrame(ctx)
	}
}

func (r *clipRecorder) captureBaselineFrame(ctx context.Context) {
	r.mu.Lock()
	if r.stopped || !r.started || r.tempDir == "" {
		r.mu.Unlock()
		return
	}
	tempDir := r.tempDir
	r.mu.Unlock()

	if r.page == nil || r.page.isClosed() {
		return
	}
	shotCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	pngData, err := r.page.browser.Screenshot(shotCtx)
	cancel()
	if err != nil || len(pngData) == 0 {
		return
	}
	ts := time.Now()

	r.mu.Lock()
	if r.stopped || !r.started || r.tempDir != tempDir {
		r.mu.Unlock()
		return
	}
	var frameName string
	if len(r.frames) == 0 && r.nextFrameSeq == 0 {
		frameName = "frame_000000.png"
	} else {
		r.nextFrameSeq++
		frameName = fmt.Sprintf("frame_%06d.png", r.nextFrameSeq)
	}
	framePath := filepath.Join(tempDir, frameName)
	r.mu.Unlock()

	if err := os.WriteFile(framePath, pngData, 0o600); err != nil {
		return
	}

	r.mu.Lock()
	if !r.stopped && r.started {
		if r.firstFrameAt.IsZero() || ts.Before(r.firstFrameAt) {
			r.firstFrameAt = ts
		}
		r.frames = append(r.frames, capturedFrame{path: framePath, at: ts})
	}
	r.mu.Unlock()
}

func (r *clipRecorder) RecordStep(caption string) {
	r.mu.Lock()
	r.steps = append(r.steps, recordedStep{
		at:      time.Now(),
		caption: caption,
	})
	r.mu.Unlock()
}

func (r *clipRecorder) RecordCursorSegment(startAt, endAt time.Time, fromX, fromY, ctrlX, ctrlY, toX, toY float64, style video.PointerStyle) {
	r.mu.Lock()
	if !r.stopped {
		r.segments = append(r.segments, recordedSegment{
			startAt: startAt,
			endAt:   endAt,
			fromX:   fromX,
			fromY:   fromY,
			ctrlX:   ctrlX,
			ctrlY:   ctrlY,
			toX:     toX,
			toY:     toY,
			style:   style,
		})
	}
	r.mu.Unlock()
}

func (r *clipRecorder) RecordClick(at, releaseAt time.Time, x, y float64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return -1
	}
	r.clicks = append(r.clicks, recordedClick{
		at:        at,
		releaseAt: releaseAt,
		x:         x,
		y:         y,
	})
	return len(r.clicks) - 1
}

func (r *clipRecorder) UpdateClickRelease(idx int, releaseAt time.Time) {
	if idx < 0 {
		return
	}
	r.mu.Lock()
	if !r.stopped && idx < len(r.clicks) && releaseAt.After(r.clicks[idx].at) {
		r.clicks[idx].releaseAt = releaseAt
	}
	r.mu.Unlock()
}

func (r *clipRecorder) RecordHighlight(startAt, endAt time.Time, box video.Rect) {
	r.mu.Lock()
	if !r.stopped {
		r.highlights = append(r.highlights, recordedHighlight{
			startAt: startAt,
			endAt:   endAt,
			box:     box,
		})
	}
	r.mu.Unlock()
}

func (r *clipRecorder) RecordDropdown(openAt, closeAt time.Time, anchor video.Rect, options []video.DropdownOption, targetIdx int, dark bool, fontSize float64) {
	vpW, vpH := 1280, 800
	if r.page != nil {
		vp := r.page.viewport.normalized()
		vpW, vpH = vp.Width, vp.Height
	}
	optsCopy := append([]video.DropdownOption(nil), options...)
	r.mu.Lock()
	if !r.stopped {
		r.dropdowns = append(r.dropdowns, recordedDropdown{
			openAt:    openAt,
			closeAt:   closeAt,
			anchor:    anchor,
			options:   optsCopy,
			targetIdx: targetIdx,
			dark:      dark,
			viewportW: vpW,
			viewportH: vpH,
			fontSize:  fontSize,
		})
	}
	r.mu.Unlock()
}

func (r *clipRecorder) timelineSnapshot() video.PointerTimeline {
	r.mu.Lock()
	base := r.firstFrameAt
	if base.IsZero() {
		base = r.startedAt
	}
	segs := append([]recordedSegment(nil), r.segments...)
	clicks := append([]recordedClick(nil), r.clicks...)
	highlights := append([]recordedHighlight(nil), r.highlights...)
	dropdowns := append([]recordedDropdown(nil), r.dropdowns...)
	navTimes := append([]time.Time(nil), r.navTimes...)
	r.mu.Unlock()
	return buildPointerTimeline(base, segs, clicks, highlights, dropdowns, navTimes)
}

func buildPointerTimeline(base time.Time, segs []recordedSegment, clicks []recordedClick, highlights []recordedHighlight, dropdowns []recordedDropdown, navTimes []time.Time) video.PointerTimeline {
	toMS := func(t time.Time) int64 {
		if base.IsZero() || t.IsZero() {
			return 0
		}
		return max(0, t.Sub(base).Milliseconds())
	}
	navOffsets := make([]int64, 0, len(navTimes))
	for _, nt := range navTimes {
		if nt.IsZero() {
			continue
		}
		navOffsets = append(navOffsets, toMS(nt))
	}
	sort.Slice(navOffsets, func(i, j int) bool { return navOffsets[i] < navOffsets[j] })
	nextNavAfter := func(ms int64) (int64, bool) {
		for _, n := range navOffsets {
			if n > ms {
				return n, true
			}
		}
		return 0, false
	}

	tl := video.PointerTimeline{
		Segments:   make([]video.CursorSegment, 0, len(segs)),
		Clicks:     make([]video.ClickEvent, 0, len(clicks)),
		Highlights: make([]video.HighlightEvent, 0, len(highlights)),
		Dropdowns:  make([]video.DropdownEvent, 0, len(dropdowns)),
	}
	for _, s := range segs {
		st := toMS(s.startAt)
		en := max(st, toMS(s.endAt))
		tl.Segments = append(tl.Segments, video.CursorSegment{
			StartMS: st,
			EndMS:   en,
			FromX:   s.fromX,
			FromY:   s.fromY,
			CtrlX:   s.ctrlX,
			CtrlY:   s.ctrlY,
			ToX:     s.toX,
			ToY:     s.toY,
			Style:   s.style,
		})
	}
	for _, c := range clicks {
		at := toMS(c.at)
		rel := toMS(c.releaseAt)
		if rel <= at {
			rel = at + 75
		}
		durMS := int64(420)
		if navMS, ok := nextNavAfter(at); ok && navMS < at+durMS {
			durMS = max(80, navMS-at)
			if rel > at+durMS {
				rel = at + durMS
			}
		}
		tl.Clicks = append(tl.Clicks, video.ClickEvent{
			AtMS:       at,
			ReleaseMS:  rel,
			X:          c.x,
			Y:          c.y,
			DurationMS: durMS,
		})
	}
	for _, h := range highlights {
		st := toMS(h.startAt)
		en := toMS(h.endAt)
		if en <= st {
			en = st + 380
		}
		if navMS, ok := nextNavAfter(st); ok && navMS < en {
			en = max(st+80, navMS)
		}
		tl.Highlights = append(tl.Highlights, video.HighlightEvent{
			StartMS: st,
			EndMS:   en,
			Box:     h.box,
		})
	}
	for _, d := range dropdowns {
		op := toMS(d.openAt)
		cl := toMS(d.closeAt)
		if cl < op {
			cl = op
		}
		tl.Dropdowns = append(tl.Dropdowns, video.DropdownEvent{
			OpenMS:      op,
			CloseMS:     cl,
			Anchor:      d.anchor,
			Options:     append([]video.DropdownOption(nil), d.options...),
			TargetIndex: d.targetIdx,
			Dark:        d.dark,
			ViewportW:   d.viewportW,
			ViewportH:   d.viewportH,
			FontSize:    d.fontSize,
		})
	}
	return tl
}

func (r *clipRecorder) onFrame(frame ScreencastFrame) {
	if len(frame.Data) == 0 {
		return
	}
	r.mu.Lock()
	if r.stopped || !r.started || r.tempDir == "" {
		r.mu.Unlock()
		return
	}
	// Suppress blank about:blank frames before the first real app navigation.
	if !r.navigatedToApp {
		if r.page.health != nil && r.page.health.NavigatedToApp() {
			r.navigatedToApp = true
		} else {
			r.mu.Unlock()
			return
		}
	}
	r.nextFrameSeq++
	idx := r.nextFrameSeq
	framePath := filepath.Join(r.tempDir, fmt.Sprintf("frame_%06d.jpg", idx))
	ts := frame.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	r.mu.Unlock()

	if err := os.WriteFile(framePath, frame.Data, 0o600); err != nil {
		return
	}

	r.mu.Lock()
	if !r.stopped && r.started {
		if r.firstFrameAt.IsZero() || ts.Before(r.firstFrameAt) {
			r.firstFrameAt = ts
		}
		r.frames = append(r.frames, capturedFrame{path: framePath, at: ts})
	}
	r.mu.Unlock()
}

// StopAndFlush stops the screencast, encodes captured frames into an MP4 clip
// when ffmpeg is available and at least one real non-about:blank frame exists,
// and atomically writes the .meta.json sidecar via temp file + os.Rename.
func (r *clipRecorder) StopAndFlush(ctx context.Context, navigatedToApp bool) error {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil
	}
	r.stopped = true
	tempDir := r.tempDir
	wasStarted := r.started
	navigated := navigatedToApp || r.navigatedToApp
	unsub := r.unsub
	r.unsub = nil
	r.mu.Unlock()

	if unsub != nil {
		unsub()
	}

	defer func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}()

	// Capture one final viewport screenshot before stopping screencast so the
	// settled end state (flash banner, modal close, redirect result) is always
	// present in the recorded clip.
	var finalFrame *capturedFrame
	if navigated && tempDir != "" && !r.page.isClosed() {
		shotCtx, shotCancel := context.WithTimeout(ctx, 2*time.Second)
		pngData, shotErr := r.page.browser.Screenshot(shotCtx)
		shotCancel()
		if shotErr == nil && len(pngData) > 0 {
			finalPath := filepath.Join(tempDir, "frame_final.png")
			if writeErr := os.WriteFile(finalPath, pngData, 0o600); writeErr == nil {
				finalFrame = &capturedFrame{path: finalPath, at: time.Now()}
			}
		}
	}

	if wasStarted {
		_ = r.page.browser.StopScreencast(ctx)
	}

	r.mu.Lock()
	frames := append([]capturedFrame(nil), r.frames...)
	recSteps := append([]recordedStep(nil), r.steps...)
	recSegs := append([]recordedSegment(nil), r.segments...)
	recClicks := append([]recordedClick(nil), r.clicks...)
	recHighlights := append([]recordedHighlight(nil), r.highlights...)
	recDropdowns := append([]recordedDropdown(nil), r.dropdowns...)
	recNavTimes := append([]time.Time(nil), r.navTimes...)
	startedAt := r.startedAt
	navigated = navigated || r.navigatedToApp
	r.mu.Unlock()

	// Suppress blank about:blank primary pages that never navigated to an app URL.
	if !navigated {
		return nil
	}
	if finalFrame != nil {
		frames = append(frames, *finalFrame)
	}
	if len(frames) == 0 {
		return nil
	}
	sort.SliceStable(frames, func(i, j int) bool {
		return frames[i].at.Before(frames[j].at)
	})

	ffmpegPath, ffprobePath, err := video.FindFFmpeg()
	if err != nil {
		return err
	}

	outDir := r.page.suite.opts.VideoOutDir
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create clips output dir: %w", err)
	}

	wf := r.page.suite.CurrentWorkflow()
	role := r.page.role
	if role == "" {
		role = wf.Role
	}
	if role == "" {
		role = "public"
	}
	wfID := wf.ID
	if wfID == "" {
		wfID = sanitizeClipSegment(r.page.suite.t.Name())
	}
	baseName := fmt.Sprintf("%s__%s__%s",
		sanitizeClipSegment(role),
		sanitizeClipSegment(wfID),
		UniqueSuffix(r.page.suite.t),
	)

	videoFileName := baseName + ".mp4"
	videoAbs := filepath.Join(outDir, videoFileName)
	tmpVideoAbs := filepath.Join(outDir, "."+baseName+".tmp.mp4")

	baseTime := frames[0].at
	if baseTime.IsZero() {
		baseTime = startedAt
	}

	frameOffsetsMS := make([]int64, len(frames))
	for i, f := range frames {
		var off int64
		if !baseTime.IsZero() && !f.at.IsZero() {
			off = max(0, f.at.Sub(baseTime).Milliseconds())
		}
		if i > 0 && off < frameOffsetsMS[i-1] {
			off = frameOffsetsMS[i-1]
		}
		frameOffsetsMS[i] = off
	}

	steps := make([]video.StepCaption, 0, len(recSteps))
	for _, st := range recSteps {
		var off int64
		if !baseTime.IsZero() && !st.at.IsZero() {
			off = max(0, st.at.Sub(baseTime).Milliseconds())
		}
		steps = append(steps, video.StepCaption{
			OffsetMS: off,
			Caption:  st.caption,
		})
	}

	timeline := buildPointerTimeline(baseTime, recSegs, recClicks, recHighlights, recDropdowns, recNavTimes)

	endHoldMS := r.endHold.Milliseconds()
	if endHoldMS < 250 {
		endHoldMS = 500
	}
	totalMS := max(frameOffsetsMS[len(frameOffsetsMS)-1], timeline.LastEventMS()) + endHoldMS
	if totalMS < max(500, endHoldMS) {
		totalMS = max(500, endHoldMS)
	}

	vp := r.page.viewport.normalized()
	w := vp.Width
	h := vp.Height
	if w%2 != 0 {
		w++
	}
	if h%2 != 0 {
		h++
	}

	if r.cursorEnabled {
		rt := video.ResolveTheme(r.theme, role)
		compOpts := video.PointerCompositeOptions{
			Accent:      rt.Accent,
			FontPath:    rt.FontPath,
			CursorScale: rt.CursorScale,
		}
		if err := encodeClipWithCursor(ctx, ffmpegPath, tmpVideoAbs, frames, frameOffsetsMS, &timeline, w, h, r.fps, r.crf, totalMS, compOpts); err != nil {
			_ = os.Remove(tmpVideoAbs)
			return fmt.Errorf("encode clip %s: %w", videoFileName, err)
		}
	} else {
		if err := encodeClipFFConcat(ctx, ffmpegPath, tempDir, tmpVideoAbs, frames, w, h, r.fps, r.crf, r.endHold); err != nil {
			_ = os.Remove(tmpVideoAbs)
			return fmt.Errorf("encode clip %s: %w", videoFileName, err)
		}
	}

	if err := os.Rename(tmpVideoAbs, videoAbs); err != nil {
		_ = os.Remove(tmpVideoAbs)
		return fmt.Errorf("publish clip %s: %w", videoFileName, err)
	}

	durationMS, probeErr := video.ProbeDurationMS(ctx, ffprobePath, videoAbs)
	if probeErr != nil || durationMS <= 0 {
		durationMS = totalMS
	}

	title := wf.Title
	if title == "" {
		title = r.page.suite.t.Name()
	}

	meta := video.ClipMeta{
		Role:           role,
		WorkflowID:     wfID,
		Title:          title,
		Story:          wf.Story,
		Module:         wf.Module,
		SpecFile:       wf.SpecFile,
		LifecycleChain: wf.LifecycleChain,
		TestName:       r.page.suite.t.Name(),
		Viewport:       vp.Name,
		Width:          w,
		Height:         h,
		FPS:            r.fps,
		Profile:        string(r.profile),
		CursorEnabled:  r.cursorEnabled,
		VideoFile:      videoFileName,
		DurationMS:     durationMS,
		Steps:          steps,
		RecordedAt:     time.Now().UTC(),
	}

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	metaBytes = append(metaBytes, '\n')

	metaAbs := filepath.Join(outDir, baseName+".meta.json")
	tmpMeta, err := os.CreateTemp(outDir, "."+baseName+".meta.*.tmp")
	if err != nil {
		return err
	}
	tmpMetaPath := tmpMeta.Name()
	if _, err := tmpMeta.Write(metaBytes); err != nil {
		_ = tmpMeta.Close()
		_ = os.Remove(tmpMetaPath)
		return err
	}
	if err := tmpMeta.Close(); err != nil {
		_ = os.Remove(tmpMetaPath)
		return err
	}
	if err := os.Rename(tmpMetaPath, metaAbs); err != nil {
		_ = os.Remove(tmpMetaPath)
		return err
	}
	return nil
}

func encodeClipWithCursor(
	ctx context.Context,
	ffmpegPath, outPath string,
	frames []capturedFrame,
	frameOffsetsMS []int64,
	timeline *video.PointerTimeline,
	w, h, fps, crf int,
	totalMS int64,
	compOpts video.PointerCompositeOptions,
) error {
	cmd := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-y",
		"-f", "rawvideo",
		"-pix_fmt", "rgba",
		"-s", fmt.Sprintf("%dx%d", w, h),
		"-r", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", fmt.Sprintf("%d", crf),
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		outPath,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}

	totalFrames := max(1, int(math.Ceil(float64(totalMS)*float64(fps)/1000.0)))
	baseFrame := solidRGBA(w, h, color.RGBA{R: 15, G: 23, B: 42, A: 255})
	workBuf := image.NewRGBA(image.Rect(0, 0, w, h))

	frameIdx := 0
	decodedIdx := -1
	var writeErr error

	for i := 0; i < totalFrames; i++ {
		if ctx.Err() != nil {
			writeErr = ctx.Err()
			break
		}
		tMS := float64(i) * 1000.0 / float64(fps)
		for frameIdx+1 < len(frames) && float64(frameOffsetsMS[frameIdx+1]) <= tMS {
			frameIdx++
		}
		if frameIdx != decodedIdx {
			if decoded, decErr := decodeAndFitRGBA(frames[frameIdx].path, w, h); decErr == nil && decoded != nil {
				baseFrame = decoded
			}
			decodedIdx = frameIdx
		}

		copy(workBuf.Pix, baseFrame.Pix)
		if timeline != nil {
			state := timeline.Evaluate(tMS)
			if state.Visible || len(state.Ripples) > 0 || len(state.Highlights) > 0 || len(state.Dropdowns) > 0 {
				video.CompositePointerFrameWithOptions(workBuf, state, compOpts)
			}
		}

		if _, err := stdin.Write(workBuf.Pix); err != nil {
			writeErr = err
			break
		}
	}

	_ = stdin.Close()
	waitErr := cmd.Wait()
	if writeErr != nil {
		return fmt.Errorf("stream frames to ffmpeg: %w (%s)", writeErr, strings.TrimSpace(stderr.String()))
	}
	if waitErr != nil {
		return fmt.Errorf("ffmpeg rawvideo encode: %w (%s)", waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func encodeClipFFConcat(
	ctx context.Context,
	ffmpegPath, tempDir, outPath string,
	frames []capturedFrame,
	w, h, fps, crf int,
	endHold time.Duration,
) error {
	concatPath := filepath.Join(tempDir, "frames.ffconcat")
	var concatBuf strings.Builder
	concatBuf.WriteString("ffconcat version 1.0\n")
	minDur := 1.0 / float64(fps)
	endHoldSec := endHold.Seconds()
	if endHoldSec < 0.25 {
		endHoldSec = 0.50
	}
	for i, f := range frames {
		var dur float64
		if i+1 < len(frames) {
			dur = frames[i+1].at.Sub(f.at).Seconds()
			if dur < minDur {
				dur = minDur
			}
			if dur > 5.0 {
				dur = 5.0
			}
		} else {
			dur = endHoldSec
		}
		escaped := strings.ReplaceAll(f.path, "'", `'\''`)
		fmt.Fprintf(&concatBuf, "file '%s'\nduration %.3f\n", escaped, dur)
	}
	lastEscaped := strings.ReplaceAll(frames[len(frames)-1].path, "'", `'\''`)
	fmt.Fprintf(&concatBuf, "file '%s'\n", lastEscaped)

	if err := os.WriteFile(concatPath, []byte(concatBuf.String()), 0o600); err != nil {
		return err
	}

	cmd := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", concatPath,
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=#0f172a,setsar=1,fps=%d", w, h, w, h, fps),
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", fmt.Sprintf("%d", crf),
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		outPath,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	return img
}

func decodeAndFitRGBA(path string, targetW, targetH int) (*image.RGBA, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, fmt.Errorf("empty decoded frame %s", path)
	}

	// Fast path when Chrome frame already matches target viewport dimensions.
	if srcW == targetW && srcH == targetH {
		dst := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
		draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)
		return dst, nil
	}

	// Convert source into dense RGBA for fast bilinear scaling.
	srcRGBA := image.NewRGBA(image.Rect(0, 0, srcW, srcH))
	draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)

	dst := solidRGBA(targetW, targetH, color.RGBA{R: 15, G: 23, B: 42, A: 255})
	scale := math.Min(float64(targetW)/float64(srcW), float64(targetH)/float64(srcH))
	scaledW := max(1, int(math.Round(float64(srcW)*scale)))
	scaledH := max(1, int(math.Round(float64(srcH)*scale)))
	if scaledW > targetW {
		scaledW = targetW
	}
	if scaledH > targetH {
		scaledH = targetH
	}
	offX := (targetW - scaledW) / 2
	offY := (targetH - scaledH) / 2

	xRatio := float64(srcW) / float64(scaledW)
	yRatio := float64(srcH) / float64(scaledH)

	for dy := 0; dy < scaledH; dy++ {
		sy := (float64(dy)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(math.Floor(sy))
		y1 := min(srcH-1, y0+1)
		fy := sy - float64(y0)
		invFY := 1 - fy

		dstRow := (offY+dy)*dst.Stride + offX*4
		row0 := y0 * srcRGBA.Stride
		row1 := y1 * srcRGBA.Stride

		for dx := 0; dx < scaledW; dx++ {
			sx := (float64(dx)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(math.Floor(sx))
			x1 := min(srcW-1, x0+1)
			fx := sx - float64(x0)
			invFX := 1 - fx

			p00 := row0 + x0*4
			p10 := row0 + x1*4
			p01 := row1 + x0*4
			p11 := row1 + x1*4

			w00 := invFX * invFY
			w10 := fx * invFY
			w01 := invFX * fy
			w11 := fx * fy

			dp := dstRow + dx*4
			dst.Pix[dp+0] = uint8(float64(srcRGBA.Pix[p00+0])*w00 + float64(srcRGBA.Pix[p10+0])*w10 + float64(srcRGBA.Pix[p01+0])*w01 + float64(srcRGBA.Pix[p11+0])*w11)
			dst.Pix[dp+1] = uint8(float64(srcRGBA.Pix[p00+1])*w00 + float64(srcRGBA.Pix[p10+1])*w10 + float64(srcRGBA.Pix[p01+1])*w01 + float64(srcRGBA.Pix[p11+1])*w11)
			dst.Pix[dp+2] = uint8(float64(srcRGBA.Pix[p00+2])*w00 + float64(srcRGBA.Pix[p10+2])*w10 + float64(srcRGBA.Pix[p01+2])*w01 + float64(srcRGBA.Pix[p11+2])*w11)
			dst.Pix[dp+3] = 255
		}
	}
	return dst, nil
}

func sanitizeClipSegment(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "clip"
	}
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}
