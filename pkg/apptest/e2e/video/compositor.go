package video

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// StepCaption records a timestamped workflow step caption relative to clip start.
type StepCaption struct {
	OffsetMS int64  `json:"offset_ms"`
	Caption  string `json:"caption"`
}

// ClipMeta is the atomic metadata sidecar emitted alongside each raw recorded clip.
type ClipMeta struct {
	Role           string        `json:"role"`
	WorkflowID     string        `json:"workflow_id"`
	Title          string        `json:"title"`
	Story          string        `json:"story,omitempty"`
	Module         string        `json:"module,omitempty"`
	SpecFile       string        `json:"spec_file,omitempty"`
	LifecycleChain string        `json:"lifecycle_chain,omitempty"`
	TestName       string        `json:"test_name,omitempty"`
	Viewport       string        `json:"viewport"`
	Width          int           `json:"width"`
	Height         int           `json:"height"`
	FPS            int           `json:"fps,omitempty"`
	Profile        string        `json:"profile,omitempty"`
	CursorEnabled  bool          `json:"cursor_enabled,omitempty"`
	VideoFile      string        `json:"video_file"`
	DurationMS     int64         `json:"duration_ms"`
	Steps          []StepCaption `json:"steps,omitempty"`
	RecordedAt     time.Time     `json:"recorded_at"`
}

// Chapter describes one workflow chapter inside a merged role reel.
type Chapter struct {
	WorkflowID     string        `json:"workflow_id"`
	Title          string        `json:"title"`
	Role           string        `json:"role"`
	Story          string        `json:"story,omitempty"`
	Module         string        `json:"module,omitempty"`
	SpecFile       string        `json:"spec_file,omitempty"`
	LifecycleChain string        `json:"lifecycle_chain,omitempty"`
	TestName       string        `json:"test_name,omitempty"`
	StartMS        int64         `json:"start_ms"`
	EndMS          int64         `json:"end_ms"`
	DurationMS     int64         `json:"duration_ms"`
	IntroMS        int64         `json:"intro_ms,omitempty"`
	PosterPath     string        `json:"poster_path,omitempty"`
	Steps          []StepCaption `json:"steps,omitempty"`
}

// RoleReel describes a merged per-role (and viewport) chaptered MP4 video reel.
type RoleReel struct {
	Role       string    `json:"role"`
	Viewport   string    `json:"viewport"`
	VideoPath  string    `json:"video_path"`
	PosterPath string    `json:"poster_path"`
	DurationMS int64     `json:"duration_ms"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	Chapters   []Chapter `json:"chapters"`
}

// Manifest is the machine-readable manifest.json output produced by Compose.
type Manifest struct {
	GeneratedAt time.Time  `json:"generated_at"`
	Reels       []RoleReel `json:"reels"`
}

// ComposeOptions configures Compose.
type ComposeOptions struct {
	ClipsDir      string
	OutDir        string
	KeepClips     bool
	FFmpegPath    string
	FFprobePath   string
	IntroDuration time.Duration
	FPS           int

	// Profile selects default quality, FPS, overlay, and transition behavior
	// ("fast", "review", or "showcase"; "demo" is an alias for "showcase").
	Profile string
	// Overlay selects the clip overlay style ("review", "minimal", or "clean").
	// Defaults to "review", or "minimal" when Profile is "showcase".
	Overlay string
	// BrowserFrame wraps each clip in a showcase browser window frame when true.
	BrowserFrame bool
	// Transitions enables subtle fade-in/fade-out transitions. When nil, defaults
	// to true for "review"/"showcase" and false for "fast".
	Transitions *bool
	// CRF overrides H.264 quality (defaults: 19 showcase, 21 review, 23 fast).
	CRF int
	// NoIntro disables chapter intro title cards even in review overlay mode.
	NoIntro bool
	// Theme configures brand/marketing styling (preset, accent, backdrop,
	// frame style, custom TrueType/OpenType font, brand labels, cursor scale).
	Theme Theme
}

type composeConfig struct {
	profile      string
	overlay      string
	browserFrame bool
	transitions  bool
	crf          int
	introDur     time.Duration
	fps          int
	theme        Theme
}

type loadedClip struct {
	meta      ClipMeta
	metaPath  string
	videoPath string
}

type reelGroupKey struct {
	role     string
	viewport string
}

// Compose reads all *.meta.json files from opts.ClipsDir, decorates each clip
// with optional intro title cards, showcase framing, and overlays, concatenates
// per role (and viewport) into H.264 yuv420p MP4 reels with embedded FFMETADATA1
// chapter markers, extracts poster thumbnails, writes manifest.json, and deletes
// raw clips unless opts.KeepClips is true.
func Compose(ctx context.Context, opts ComposeOptions) (Manifest, error) {
	if strings.TrimSpace(opts.ClipsDir) == "" {
		return Manifest{}, errors.New("video: Compose requires ClipsDir")
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return Manifest{}, errors.New("video: Compose requires OutDir")
	}
	if err := ValidateTheme(opts.Theme); err != nil {
		return Manifest{}, err
	}

	ffmpegPath := opts.FFmpegPath
	ffprobePath := opts.FFprobePath
	if ffmpegPath == "" || ffprobePath == "" {
		foundFFmpeg, foundFFprobe, err := FindFFmpeg()
		if err != nil {
			return Manifest{}, err
		}
		if ffmpegPath == "" {
			ffmpegPath = foundFFmpeg
		}
		if ffprobePath == "" {
			ffprobePath = foundFFprobe
		}
	}

	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return Manifest{}, fmt.Errorf("video: create output dir: %w", err)
	}
	postersDir := filepath.Join(opts.OutDir, "posters")
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		return Manifest{}, fmt.Errorf("video: create posters dir: %w", err)
	}

	clips, err := loadClips(ctx, opts.ClipsDir, ffprobePath)
	if err != nil {
		return Manifest{}, err
	}

	manifest := Manifest{
		GeneratedAt: time.Now().UTC(),
		Reels:       []RoleReel{},
	}
	if len(clips) == 0 {
		if err := writeManifest(filepath.Join(opts.OutDir, "manifest.json"), manifest); err != nil {
			return Manifest{}, err
		}
		return manifest, nil
	}

	cfg := resolveComposeConfig(opts, clips)

	// Group clips by (role, viewport), plus an optional lifecycle-chains reel.
	groups := map[reelGroupKey][]loadedClip{}
	for _, c := range clips {
		role := normalizeRole(c.meta.Role)
		vp := normalizeViewport(c.meta.Viewport)
		key := reelGroupKey{role: role, viewport: vp}
		groups[key] = append(groups[key], c)

		if strings.TrimSpace(c.meta.LifecycleChain) != "" {
			chainKey := reelGroupKey{role: "lifecycle-chains", viewport: vp}
			groups[chainKey] = append(groups[chainKey], c)
		}
	}

	keys := make([]reelGroupKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		// Place lifecycle-chains after regular roles.
		iChain := keys[i].role == "lifecycle-chains"
		jChain := keys[j].role == "lifecycle-chains"
		if iChain != jChain {
			return !iChain
		}
		if keys[i].role != keys[j].role {
			return keys[i].role < keys[j].role
		}
		return keys[i].viewport < keys[j].viewport
	})

	workDir, err := os.MkdirTemp("", "cicadel-video-compose-*")
	if err != nil {
		return Manifest{}, fmt.Errorf("video: create temp workspace: %w", err)
	}
	defer os.RemoveAll(workDir)

	for _, key := range keys {
		groupClips := groups[key]
		sort.SliceStable(groupClips, func(i, j int) bool {
			if key.role == "lifecycle-chains" && groupClips[i].meta.LifecycleChain != groupClips[j].meta.LifecycleChain {
				return groupClips[i].meta.LifecycleChain < groupClips[j].meta.LifecycleChain
			}
			if groupClips[i].meta.WorkflowID != groupClips[j].meta.WorkflowID {
				return groupClips[i].meta.WorkflowID < groupClips[j].meta.WorkflowID
			}
			if groupClips[i].meta.TestName != groupClips[j].meta.TestName {
				return groupClips[i].meta.TestName < groupClips[j].meta.TestName
			}
			return groupClips[i].meta.VideoFile < groupClips[j].meta.VideoFile
		})

		reel, err := composeReel(ctx, ffmpegPath, ffprobePath, workDir, opts.OutDir, key, groupClips, cfg)
		if err != nil {
			return Manifest{}, err
		}
		manifest.Reels = append(manifest.Reels, reel)
	}

	if err := writeManifest(filepath.Join(opts.OutDir, "manifest.json"), manifest); err != nil {
		return Manifest{}, err
	}

	if !opts.KeepClips {
		for _, c := range clips {
			_ = os.Remove(c.metaPath)
			_ = os.Remove(c.videoPath)
		}
	}

	return manifest, nil
}

func resolveComposeConfig(opts ComposeOptions, clips []loadedClip) composeConfig {
	profile := normalizeComposeProfile(opts.Profile)
	overlay := normalizeComposeOverlay(opts.Overlay, profile)

	crf := opts.CRF
	if crf <= 0 {
		switch profile {
		case "showcase":
			crf = 19
		case "fast":
			crf = 23
		default:
			crf = 21
		}
	}

	fps := opts.FPS
	if fps <= 0 {
		for _, c := range clips {
			if c.meta.FPS > 0 {
				fps = c.meta.FPS
				break
			}
		}
	}
	if fps <= 0 {
		switch profile {
		case "showcase":
			fps = 30
		case "fast":
			fps = 15
		default:
			fps = 24
		}
	}

	var introDur time.Duration
	switch {
	case opts.NoIntro || opts.IntroDuration < 0 || overlay == "clean":
		introDur = 0
	case opts.IntroDuration > 0:
		introDur = opts.IntroDuration
	case overlay == "minimal" || profile == "showcase":
		introDur = 1800 * time.Millisecond
	default:
		introDur = 2200 * time.Millisecond
	}

	transitions := profile != "fast"
	if opts.Transitions != nil {
		transitions = *opts.Transitions
	}

	return composeConfig{
		profile:      profile,
		overlay:      overlay,
		browserFrame: opts.BrowserFrame,
		transitions:  transitions,
		crf:          crf,
		introDur:     introDur,
		fps:          fps,
		theme:        opts.Theme,
	}
}

func normalizeComposeProfile(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fast":
		return "fast"
	case "showcase", "demo":
		return "showcase"
	default:
		return "review"
	}
}

func normalizeComposeOverlay(raw, profile string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "minimal":
		return "minimal"
	case "clean":
		return "clean"
	case "review":
		return "review"
	default:
		if profile == "showcase" {
			return "minimal"
		}
		return "review"
	}
}

func loadClips(ctx context.Context, clipsDir, ffprobePath string) ([]loadedClip, error) {
	entries, err := os.ReadDir(clipsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("video: read clips dir: %w", err)
	}
	var loaded []loadedClip
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		metaPath := filepath.Join(clipsDir, entry.Name())
		raw, err := os.ReadFile(metaPath)
		if err != nil || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var meta ClipMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}
		if strings.TrimSpace(meta.VideoFile) == "" {
			continue
		}
		videoPath := meta.VideoFile
		if !filepath.IsAbs(videoPath) {
			videoPath = filepath.Join(clipsDir, videoPath)
		}
		info, err := os.Stat(videoPath)
		if err != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		if meta.DurationMS <= 0 {
			dur, probeErr := ProbeDurationMS(ctx, ffprobePath, videoPath)
			if probeErr != nil || dur <= 0 {
				continue
			}
			meta.DurationMS = dur
		}
		if meta.Width <= 0 || meta.Height <= 0 {
			if si, probeErr := ProbeStreamInfo(ctx, ffprobePath, videoPath); probeErr == nil && si.Width > 0 && si.Height > 0 {
				meta.Width = si.Width
				meta.Height = si.Height
			} else {
				meta.Width = 1280
				meta.Height = 800
			}
		}
		loaded = append(loaded, loadedClip{
			meta:      meta,
			metaPath:  metaPath,
			videoPath: videoPath,
		})
	}
	return loaded, nil
}

func composeReel(
	ctx context.Context,
	ffmpegPath, ffprobePath, workDir, outDir string,
	key reelGroupKey,
	clips []loadedClip,
	cfg composeConfig,
) (RoleReel, error) {
	slug := safeSlug(key.role)
	if key.viewport != "" && key.viewport != "desktop" {
		slug += "-" + safeSlug(key.viewport)
	}
	reelWork := filepath.Join(workDir, slug)
	if err := os.MkdirAll(reelWork, 0o755); err != nil {
		return RoleReel{}, err
	}

	targetW := makeEven(clips[0].meta.Width)
	targetH := makeEven(clips[0].meta.Height)
	if targetW < 64 {
		targetW = 1280
	}
	if targetH < 64 {
		targetH = 800
	}

	reelTheme := cfg.theme
	canvasW, canvasH := targetW, targetH
	if cfg.browserFrame {
		reelTheme.FrameStyle = ResolveFrameStyle(cfg.theme.FrameStyle, key.viewport, targetW, targetH)
		canvasW, canvasH, _, _, _, _ = BrowserFrameLayoutWithTheme(targetW, targetH, reelTheme)
	}

	var segmentFiles []string
	var chapters []Chapter
	var cursorMS int64
	var reelPosterRel string

	for idx, clip := range clips {
		prefix := fmt.Sprintf("ch%02d", idx+1)
		displayRole := clip.meta.Role
		if strings.TrimSpace(displayRole) == "" {
			displayRole = key.role
		}
		workflowID := strings.TrimSpace(clip.meta.WorkflowID)
		if workflowID == "" {
			workflowID = fmt.Sprintf("WF-%02d", idx+1)
		}
		title := strings.TrimSpace(clip.meta.Title)
		if title == "" {
			title = clip.meta.TestName
		}
		if title == "" {
			title = workflowID
		}

		rt := ResolveTheme(reelTheme, displayRole)

		// 1. Optional intro title card segment.
		introOpts := IntroCardOptions{Theme: reelTheme}
		if len(clips) > 1 {
			introOpts.ChapterIndex = idx + 1
			introOpts.ChapterTotal = len(clips)
		}
		var introActualMS int64
		var fallbackPosterImg *image.RGBA
		if cfg.introDur > 0 {
			introImg, err := RenderIntroCardWithOptions(canvasW, canvasH, displayRole, workflowID, title, clip.meta.Story, introOpts)
			if err != nil {
				return RoleReel{}, err
			}
			fallbackPosterImg = introImg
			introPNG := filepath.Join(reelWork, prefix+"_intro.png")
			if err := WritePNG(introPNG, introImg); err != nil {
				return RoleReel{}, err
			}
			introMP4 := filepath.Join(reelWork, prefix+"_intro.mp4")
			if err := encodeIntroSegment(ctx, ffmpegPath, introPNG, introMP4, cfg.introDur, cfg.fps, cfg.crf, cfg.transitions && idx > 0, cfg.transitions, rt.FadeColorHex); err != nil {
				return RoleReel{}, err
			}
			introActualMS, err = ProbeDurationMS(ctx, ffprobePath, introMP4)
			if err != nil || introActualMS <= 0 {
				introActualMS = cfg.introDur.Milliseconds()
			}
			segmentFiles = append(segmentFiles, introMP4)
		}

		// 2. Decorate clip with optional browser frame, overlay mode, and transitions.
		// Never fade in from black on frame 0 when no intro precedes the first clip,
		// and never fade the final frame of a reel to black so players end on the
		// crisp settled UI state.
		fadeInClip := cfg.transitions && (cfg.introDur > 0 || idx > 0)
		fadeOutClip := cfg.transitions && idx+1 < len(clips)
		decoratedMP4 := filepath.Join(reelWork, prefix+"_clip.mp4")
		if err := decorateClip(ctx, ffmpegPath, reelWork, prefix, clip, targetW, targetH, canvasW, canvasH, cfg, reelTheme, rt, displayRole, workflowID, title, fadeInClip, fadeOutClip, decoratedMP4); err != nil {
			return RoleReel{}, err
		}
		clipActualMS, err := ProbeDurationMS(ctx, ffprobePath, decoratedMP4)
		if err != nil || clipActualMS <= 0 {
			clipActualMS = clip.meta.DurationMS
		}

		// 3. Extract chapter poster thumbnail.
		posterRel := filepath.ToSlash(filepath.Join("posters", fmt.Sprintf("%s-%s.poster.png", slug, prefix)))
		posterAbs := filepath.Join(outDir, filepath.FromSlash(posterRel))
		seekSec := float64(clipActualMS) / 4000.0
		if seekSec > 2.0 {
			seekSec = 2.0
		}
		if err := extractPoster(ctx, ffmpegPath, decoratedMP4, posterAbs, seekSec); err != nil {
			if fallbackPosterImg == nil {
				fallbackPosterImg, _ = RenderIntroCardWithOptions(canvasW, canvasH, displayRole, workflowID, title, clip.meta.Story, introOpts)
			}
			if fallbackPosterImg != nil {
				_ = WritePNG(posterAbs, fallbackPosterImg)
			}
		}
		if reelPosterRel == "" {
			reelPosterRel = slug + ".poster.png"
			if data, readErr := os.ReadFile(posterAbs); readErr == nil {
				_ = os.WriteFile(filepath.Join(outDir, reelPosterRel), data, 0o644)
			}
		}

		segmentFiles = append(segmentFiles, decoratedMP4)

		startMS := cursorMS
		chapDurMS := introActualMS + clipActualMS
		endMS := startMS + chapDurMS
		cursorMS = endMS

		// Adjust step offsets relative to the chapter start (including intro card if present).
		adjustedSteps := make([]StepCaption, 0, len(clip.meta.Steps))
		for _, st := range clip.meta.Steps {
			offset := st.OffsetMS
			if offset < 0 {
				offset = 0
			}
			adjustedSteps = append(adjustedSteps, StepCaption{
				OffsetMS: introActualMS + offset,
				Caption:  st.Caption,
			})
		}

		chapters = append(chapters, Chapter{
			WorkflowID:     workflowID,
			Title:          title,
			Role:           displayRole,
			Story:          clip.meta.Story,
			Module:         clip.meta.Module,
			SpecFile:       clip.meta.SpecFile,
			LifecycleChain: clip.meta.LifecycleChain,
			TestName:       clip.meta.TestName,
			StartMS:        startMS,
			EndMS:          endMS,
			DurationMS:     chapDurMS,
			IntroMS:        introActualMS,
			PosterPath:     posterRel,
			Steps:          adjustedSteps,
		})
	}

	// 4. Write concat list and FFMETADATA1 chapter file.
	concatPath := filepath.Join(reelWork, "concat.txt")
	var concatBuf strings.Builder
	for _, seg := range segmentFiles {
		fmt.Fprintf(&concatBuf, "file '%s'\n", escapeFFConcatPath(seg))
	}
	if err := os.WriteFile(concatPath, []byte(concatBuf.String()), 0o644); err != nil {
		return RoleReel{}, err
	}

	metaPath := filepath.Join(reelWork, "chapters.ffmeta")
	if err := os.WriteFile(metaPath, []byte(buildFFMetadata(chapters)), 0o644); err != nil {
		return RoleReel{}, err
	}

	// 5. Stitch final reel with H.264 yuv420p, +faststart, and embedded chapter metadata.
	videoRel := slug + ".mp4"
	videoAbs := filepath.Join(outDir, videoRel)
	tmpOut := filepath.Join(reelWork, slug+".tmp.mp4")

	args := []string{
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", concatPath,
		"-i", metaPath,
		"-map", "0:v:0",
		"-map_metadata", "1",
		"-map_chapters", "1",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", fmt.Sprintf("%d", cfg.crf),
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", cfg.fps),
		"-movflags", "+faststart",
		tmpOut,
	}
	if err := runFFmpeg(ctx, ffmpegPath, args...); err != nil {
		return RoleReel{}, fmt.Errorf("video: stitch reel %s: %w", slug, err)
	}
	if err := moveFile(tmpOut, videoAbs); err != nil {
		return RoleReel{}, fmt.Errorf("video: publish reel %s: %w", slug, err)
	}

	finalDurMS, err := ProbeDurationMS(ctx, ffprobePath, videoAbs)
	if err != nil || finalDurMS <= 0 {
		finalDurMS = cursorMS
	}

	return RoleReel{
		Role:       key.role,
		Viewport:   key.viewport,
		VideoPath:  videoRel,
		PosterPath: reelPosterRel,
		DurationMS: finalDurMS,
		Width:      canvasW,
		Height:     canvasH,
		Chapters:   chapters,
	}, nil
}

func encodeIntroSegment(ctx context.Context, ffmpegPath, pngPath, outPath string, dur time.Duration, fps, crf int, fadeIn, fadeOut bool, fadeColorHex string) error {
	if fadeColorHex == "" {
		fadeColorHex = "#0b1120"
	}
	sec := fmt.Sprintf("%.3f", dur.Seconds())
	vf := fmt.Sprintf("fps=%d", fps)
	if dur >= 600*time.Millisecond {
		fadeD := 0.24
		if fadeIn {
			vf += fmt.Sprintf(",fade=t=in:st=0:d=%.2f:color=%s", fadeD, fadeColorHex)
		}
		if fadeOut {
			fadeOutSt := dur.Seconds() - fadeD
			if fadeOutSt < fadeD {
				fadeOutSt = fadeD
			}
			vf += fmt.Sprintf(",fade=t=out:st=%.3f:d=%.2f:color=%s", fadeOutSt, fadeD, fadeColorHex)
		}
	}
	vf += ",format=yuv420p"

	return runFFmpeg(
		ctx,
		ffmpegPath,
		"-y",
		"-loop", "1",
		"-t", sec,
		"-i", pngPath,
		"-vf", vf,
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", fmt.Sprintf("%d", crf),
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", fps),
		outPath,
	)
}

func decorateClip(
	ctx context.Context,
	ffmpegPath, reelWork, prefix string,
	clip loadedClip,
	targetW, targetH, canvasW, canvasH int,
	cfg composeConfig,
	reelTheme Theme,
	rt ResolvedTheme,
	role, workflowID, title string,
	fadeIn, fadeOut bool,
	outPath string,
) error {
	// Normalize steps sorted by OffsetMS.
	var steps []StepCaption
	for _, st := range clip.meta.Steps {
		if strings.TrimSpace(st.Caption) == "" {
			continue
		}
		offset := st.OffsetMS
		if offset < 0 {
			offset = 0
		}
		steps = append(steps, StepCaption{OffsetMS: offset, Caption: strings.TrimSpace(st.Caption)})
	}
	sort.SliceStable(steps, func(i, j int) bool {
		return steps[i].OffsetMS < steps[j].OffsetMS
	})

	inputs := []string{"-y", "-i", clip.videoPath}
	nextInputIdx := 1

	var filter strings.Builder

	padColorHex := rt.PadColorHex
	if padColorHex == "" {
		padColorHex = "#0f172a"
	}
	fadeColorHex := rt.FadeColorHex
	if fadeColorHex == "" {
		fadeColorHex = "#0b1120"
	}

	// Base video stream [v0]: either framed inside showcase device/window frame or full-bleed.
	if cfg.browserFrame {
		frameW, frameH, vpX, vpY, vpW, vpH := BrowserFrameLayoutWithTheme(targetW, targetH, reelTheme)
		canvasW, canvasH = frameW, frameH
		frameTitle := rt.BrandURL
		if frameTitle == "" {
			frameTitle = title
			if workflowID != "" && frameTitle != "" && !strings.HasPrefix(frameTitle, workflowID) {
				frameTitle = workflowID + " \u00b7 " + frameTitle
			}
		}
		frameImg, err := RenderBrowserFrameWithTheme(canvasW, canvasH, vpX, vpY, vpW, vpH, role, frameTitle, reelTheme)
		if err != nil {
			return err
		}
		framePNG := filepath.Join(reelWork, prefix+"_frame.png")
		if err := WritePNG(framePNG, frameImg); err != nil {
			return err
		}
		fgImg, err := RenderBrowserFrameForegroundWithTheme(frameImg, vpX, vpY, vpW, vpH, reelTheme)
		if err != nil {
			return err
		}
		fgPNG := filepath.Join(reelWork, prefix+"_frame_fg.png")
		if err := WritePNG(fgPNG, fgImg); err != nil {
			return err
		}
		frameIdx := nextInputIdx
		nextInputIdx++
		inputs = append(inputs, "-loop", "1", "-i", framePNG)
		fgIdx := nextInputIdx
		nextInputIdx++
		inputs = append(inputs, "-i", fgPNG)
		fmt.Fprintf(&filter,
			"[0:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,setsar=1,fps=%d[vscaled];[%d:v][vscaled]overlay=%d:%d:shortest=1[vframed];[vframed][%d:v]overlay=0:0[v0]",
			vpW, vpH, vpW, vpH, padColorHex, cfg.fps, frameIdx, vpX, vpY, fgIdx,
		)
	} else {
		fmt.Fprintf(&filter,
			"[0:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,setsar=1,fps=%d[v0]",
			canvasW, canvasH, canvasW, canvasH, padColorHex, cfg.fps,
		)
	}

	curLabel := "v0"
	clipEndSec := float64(clip.meta.DurationMS)/1000.0 + 10.0

	switch cfg.overlay {
	case "clean":
		// Zero overlay bars or captions.
	case "minimal":
		// Floating minimal chapter-title pill before the first step (or for the
		// entire clip when no steps exist), swapping cleanly to each step pill.
		baseCaption := minimalBaseCaption(title, workflowID)
		if baseCaption != "" {
			if len(steps) == 0 {
				basePillImg, err := RenderMinimalStepOverlayWithTheme(canvasW, canvasH, role, baseCaption, reelTheme)
				if err != nil {
					return err
				}
				p := filepath.Join(reelWork, prefix+"_min_base.png")
				if err := WritePNG(p, basePillImg); err != nil {
					return err
				}
				baseIdx := nextInputIdx
				nextInputIdx++
				inputs = append(inputs, "-i", p)
				fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0[vminbase]", curLabel, baseIdx)
				curLabel = "vminbase"
			} else {
				firstStart := float64(steps[0].OffsetMS) / 1000.0
				if firstStart > 0.001 {
					basePillImg, err := RenderMinimalStepOverlayWithTheme(canvasW, canvasH, role, baseCaption, reelTheme)
					if err != nil {
						return err
					}
					p := filepath.Join(reelWork, prefix+"_min_base.png")
					if err := WritePNG(p, basePillImg); err != nil {
						return err
					}
					baseIdx := nextInputIdx
					nextInputIdx++
					inputs = append(inputs, "-i", p)
					fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0:enable='lt(t,%.3f)'[vminbase]", curLabel, baseIdx, firstStart)
					curLabel = "vminbase"
				}
			}
		}
		for i, st := range steps {
			pillImg, err := RenderMinimalStepOverlayWithTheme(canvasW, canvasH, role, st.Caption, reelTheme)
			if err != nil {
				return err
			}
			p := filepath.Join(reelWork, fmt.Sprintf("%s_min_step_%02d.png", prefix, i))
			if err := WritePNG(p, pillImg); err != nil {
				return err
			}
			inIdx := nextInputIdx
			nextInputIdx++
			inputs = append(inputs, "-i", p)

			startSec := float64(st.OffsetMS) / 1000.0
			endSec := clipEndSec
			if i+1 < len(steps) {
				nextSec := float64(steps[i+1].OffsetMS) / 1000.0
				if nextSec > startSec {
					endSec = nextSec - 0.001
				} else {
					endSec = startSec
				}
			}
			nextLabel := fmt.Sprintf("vs%d", i)
			fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0:enable='between(t,%.3f,%.3f)'[%s]", curLabel, inIdx, startSec, endSec, nextLabel)
			curLabel = nextLabel
		}
	default: // "review"
		baseBarImg, err := RenderOverlayBarWithTheme(canvasW, canvasH, role, workflowID, title, "", reelTheme)
		if err != nil {
			return err
		}
		baseBarPNG := filepath.Join(reelWork, prefix+"_bar_base.png")
		if err := WritePNG(baseBarPNG, baseBarImg); err != nil {
			return err
		}
		baseIdx := nextInputIdx
		nextInputIdx++
		inputs = append(inputs, "-i", baseBarPNG)

		if len(steps) == 0 {
			fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0[vbar]", curLabel, baseIdx)
			curLabel = "vbar"
		} else {
			firstStart := float64(steps[0].OffsetMS) / 1000.0
			if firstStart > 0.001 {
				fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0:enable='lt(t,%.3f)'[vbase]", curLabel, baseIdx, firstStart)
				curLabel = "vbase"
			}
			for i, st := range steps {
				barImg, err := RenderOverlayBarWithTheme(canvasW, canvasH, role, workflowID, title, st.Caption, reelTheme)
				if err != nil {
					return err
				}
				p := filepath.Join(reelWork, fmt.Sprintf("%s_bar_step_%02d.png", prefix, i))
				if err := WritePNG(p, barImg); err != nil {
					return err
				}
				inIdx := nextInputIdx
				nextInputIdx++
				inputs = append(inputs, "-i", p)

				startSec := float64(st.OffsetMS) / 1000.0
				endSec := clipEndSec
				if i+1 < len(steps) {
					nextSec := float64(steps[i+1].OffsetMS) / 1000.0
					if nextSec > startSec {
						endSec = nextSec - 0.001
					} else {
						endSec = startSec
					}
				}
				nextLabel := fmt.Sprintf("vs%d", i)
				fmt.Fprintf(&filter, ";[%s][%d:v]overlay=0:0:enable='between(t,%.3f,%.3f)'[%s]", curLabel, inIdx, startSec, endSec, nextLabel)
				curLabel = nextLabel
			}
		}
	}

	// Optional subtle theme-matched fade-in / fade-out transitions between segments.
	clipDurSec := float64(clip.meta.DurationMS) / 1000.0
	if (fadeIn || fadeOut) && clipDurSec >= 0.90 {
		var fades []string
		fadeInD := 0.22
		fadeOutD := 0.24
		if fadeIn {
			fades = append(fades, fmt.Sprintf("fade=t=in:st=0:d=%.2f:color=%s", fadeInD, fadeColorHex))
		}
		if fadeOut {
			fadeOutSt := clipDurSec - fadeOutD
			if fadeOutSt < fadeInD {
				fadeOutSt = fadeInD
			}
			fades = append(fades, fmt.Sprintf("fade=t=out:st=%.3f:d=%.2f:color=%s", fadeOutSt, fadeOutD, fadeColorHex))
		}
		if len(fades) > 0 {
			fmt.Fprintf(&filter, ";[%s]%s[vout]", curLabel, strings.Join(fades, ","))
			curLabel = "vout"
		}
	}

	args := append(inputs,
		"-filter_complex", filter.String(),
		"-map", "["+curLabel+"]",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", fmt.Sprintf("%d", cfg.crf),
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", cfg.fps),
		outPath,
	)
	return runFFmpeg(ctx, ffmpegPath, args...)
}

func extractPoster(ctx context.Context, ffmpegPath, videoPath, posterPath string, seekSec float64) error {
	return runFFmpeg(
		ctx,
		ffmpegPath,
		"-y",
		"-ss", fmt.Sprintf("%.3f", seekSec),
		"-i", videoPath,
		"-frames:v", "1",
		posterPath,
	)
}

func buildFFMetadata(chapters []Chapter) string {
	var b strings.Builder
	b.WriteString(";FFMETADATA1\n")
	for _, ch := range chapters {
		title := ch.Title
		if ch.WorkflowID != "" {
			title = ch.WorkflowID + " \u00b7 " + ch.Title
		}
		b.WriteString("[CHAPTER]\n")
		b.WriteString("TIMEBASE=1/1000\n")
		fmt.Fprintf(&b, "START=%d\n", ch.StartMS)
		fmt.Fprintf(&b, "END=%d\n", max(ch.EndMS, ch.StartMS+1))
		fmt.Fprintf(&b, "title=%s\n", escapeFFMetadataValue(title))
	}
	return b.String()
}

func escapeFFMetadataValue(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`=`, `\=`,
		`;`, `\;`,
		`#`, `\#`,
		"\n", " ",
		"\r", " ",
	)
	return r.Replace(s)
}

func escapeFFConcatPath(p string) string {
	return strings.ReplaceAll(p, "'", `'\''`)
}

func runFFmpeg(ctx context.Context, ffmpegPath string, args ...string) error {
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return fmt.Errorf("ffmpeg failed: %w (%s)", err, msg)
	}
	return nil
}

func writeManifest(path string, m Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}

func minimalBaseCaption(title, workflowID string) string {
	t := strings.TrimSpace(title)
	if id := strings.TrimSpace(workflowID); id != "" && t != "" && strings.HasPrefix(t, id) {
		rest := strings.TrimSpace(strings.TrimPrefix(t, id))
		rest = strings.TrimLeft(rest, "\u00b7:-—– ")
		rest = strings.TrimSpace(rest)
		if rest != "" {
			t = rest
		}
	}
	return t
}

func makeEven(v int) int {
	if v <= 0 {
		return 0
	}
	if v%2 != 0 {
		return v + 1
	}
	return v
}

func normalizeRole(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return "public"
	}
	return r
}

func normalizeViewport(vp string) string {
	v := strings.ToLower(strings.TrimSpace(vp))
	if v == "" {
		return "desktop"
	}
	return v
}

func safeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "default"
	}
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
		return "default"
	}
	return out
}
