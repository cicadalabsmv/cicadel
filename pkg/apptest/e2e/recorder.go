package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

type capturedFrame struct {
	path string
	at   time.Time
}

type clipRecorder struct {
	page *Page
	fps  int

	mu             sync.Mutex
	tempDir        string
	started        bool
	stopped        bool
	navigatedToApp bool
	firstFrameAt   time.Time
	startedAt      time.Time
	frames         []capturedFrame
	steps          []video.StepCaption
}

func newClipRecorder(p *Page) *clipRecorder {
	return &clipRecorder{
		page: p,
		fps:  15,
	}
}

func (r *clipRecorder) Start(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "cicadel-e2e-frames-*")
	if err != nil {
		return err
	}

	r.mu.Lock()
	r.tempDir = dir
	r.started = true
	r.startedAt = time.Now()
	if r.page.health != nil && r.page.health.NavigatedToApp() {
		r.navigatedToApp = true
	}
	r.mu.Unlock()

	return r.page.browser.StartScreencast(ctx, r.fps, r.onFrame)
}

func (r *clipRecorder) MarkNavigated() {
	r.mu.Lock()
	r.navigatedToApp = true
	r.mu.Unlock()
}

func (r *clipRecorder) RecordStep(caption string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	base := r.firstFrameAt
	if base.IsZero() {
		base = r.startedAt
	}
	var offsetMS int64
	if !base.IsZero() {
		offsetMS = max(0, time.Since(base).Milliseconds())
	}
	r.steps = append(r.steps, video.StepCaption{
		OffsetMS: offsetMS,
		Caption:  caption,
	})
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
	idx := len(r.frames) + 1
	framePath := filepath.Join(r.tempDir, fmt.Sprintf("frame_%06d.jpg", idx))
	ts := frame.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	if r.firstFrameAt.IsZero() {
		r.firstFrameAt = ts
	}
	r.frames = append(r.frames, capturedFrame{path: framePath, at: ts})
	r.mu.Unlock()

	_ = os.WriteFile(framePath, frame.Data, 0o600)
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
	r.mu.Unlock()

	defer func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}()

	if wasStarted {
		_ = r.page.browser.StopScreencast(ctx)
	}

	r.mu.Lock()
	frames := append([]capturedFrame(nil), r.frames...)
	steps := append([]video.StepCaption(nil), r.steps...)
	navigated := navigatedToApp || r.navigatedToApp
	r.mu.Unlock()

	// Suppress blank about:blank primary pages that never navigated to an app URL.
	if !navigated {
		return nil
	}
	if len(frames) == 0 {
		// Fast static workflows may complete before Chrome pushes a screencast
		// frame; capture one viewport frame so valid app pages still emit a clip.
		shotCtx, shotCancel := context.WithTimeout(ctx, 3*time.Second)
		pngData, shotErr := r.page.browser.Screenshot(shotCtx)
		shotCancel()
		if shotErr != nil || len(pngData) == 0 {
			return nil
		}
		framePath := filepath.Join(tempDir, "frame_000001.png")
		if writeErr := os.WriteFile(framePath, pngData, 0o600); writeErr != nil {
			return nil
		}
		frames = append(frames, capturedFrame{path: framePath, at: time.Now()})
	}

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

	// Build ffconcat manifest with real monotonic inter-frame durations.
	concatPath := filepath.Join(tempDir, "frames.ffconcat")
	var concatBuf strings.Builder
	concatBuf.WriteString("ffconcat version 1.0\n")
	minDur := 1.0 / float64(r.fps)
	var totalSec float64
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
			dur = 0.500
		}
		totalSec += dur
		escaped := strings.ReplaceAll(f.path, "'", `'\''`)
		fmt.Fprintf(&concatBuf, "file '%s'\nduration %.3f\n", escaped, dur)
	}
	// Repeat the final frame path so ffmpeg honors its duration.
	lastEscaped := strings.ReplaceAll(frames[len(frames)-1].path, "'", `'\''`)
	fmt.Fprintf(&concatBuf, "file '%s'\n", lastEscaped)

	if err := os.WriteFile(concatPath, []byte(concatBuf.String()), 0o600); err != nil {
		return err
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

	cmd := exec.CommandContext(
		ctx,
		ffmpegPath,
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", concatPath,
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=#0f172a,setsar=1,fps=%d", w, h, w, h, r.fps),
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "23",
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		tmpVideoAbs,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpVideoAbs)
		return fmt.Errorf("encode clip %s: %w (%s)", videoFileName, err, strings.TrimSpace(stderr.String()))
	}
	if err := os.Rename(tmpVideoAbs, videoAbs); err != nil {
		_ = os.Remove(tmpVideoAbs)
		return fmt.Errorf("publish clip %s: %w", videoFileName, err)
	}

	durationMS, probeErr := video.ProbeDurationMS(ctx, ffprobePath, videoAbs)
	if probeErr != nil || durationMS <= 0 {
		durationMS = int64(totalSec * 1000)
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
