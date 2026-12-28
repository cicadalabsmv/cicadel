package video

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// with a 2.2s intro title card and persistent/step overlays, concatenates per
// role (and viewport) into H.264 yuv420p MP4 reels with embedded FFMETADATA1
// chapter markers, extracts poster thumbnails, writes manifest.json, and deletes
// raw clips unless opts.KeepClips is true.
func Compose(ctx context.Context, opts ComposeOptions) (Manifest, error) {
	if strings.TrimSpace(opts.ClipsDir) == "" {
		return Manifest{}, errors.New("video: Compose requires ClipsDir")
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return Manifest{}, errors.New("video: Compose requires OutDir")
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

	introDur := opts.IntroDuration
	if introDur <= 0 {
		introDur = 2200 * time.Millisecond
	}
	fps := opts.FPS
	if fps <= 0 {
		fps = 15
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

		reel, err := composeReel(ctx, ffmpegPath, ffprobePath, workDir, opts.OutDir, key, groupClips, introDur, fps)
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
	introDur time.Duration,
	fps int,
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

		// 1. Render and encode intro title card segment.
		introImg, err := RenderIntroCard(targetW, targetH, displayRole, workflowID, title, clip.meta.Story)
		if err != nil {
			return RoleReel{}, err
		}
		introPNG := filepath.Join(reelWork, prefix+"_intro.png")
		if err := WritePNG(introPNG, introImg); err != nil {
			return RoleReel{}, err
		}
		introMP4 := filepath.Join(reelWork, prefix+"_intro.mp4")
		if err := encodeIntroSegment(ctx, ffmpegPath, introPNG, introMP4, introDur, fps); err != nil {
			return RoleReel{}, err
		}
		introActualMS, err := ProbeDurationMS(ctx, ffprobePath, introMP4)
		if err != nil || introActualMS <= 0 {
			introActualMS = introDur.Milliseconds()
		}

		// 2. Decorate clip with persistent overlay bar & time-windowed step captions.
		decoratedMP4 := filepath.Join(reelWork, prefix+"_clip.mp4")
		if err := decorateClip(ctx, ffmpegPath, reelWork, prefix, clip, targetW, targetH, fps, displayRole, workflowID, title, decoratedMP4); err != nil {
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
			// Fallback to intro card PNG if frame extraction fails on a very short clip.
			_ = WritePNG(posterAbs, introImg)
		}
		if reelPosterRel == "" {
			reelPosterRel = slug + ".poster.png"
			if data, readErr := os.ReadFile(posterAbs); readErr == nil {
				_ = os.WriteFile(filepath.Join(outDir, reelPosterRel), data, 0o644)
			}
		}

		segmentFiles = append(segmentFiles, introMP4, decoratedMP4)

		startMS := cursorMS
		chapDurMS := introActualMS + clipActualMS
		endMS := startMS + chapDurMS
		cursorMS = endMS

		// Adjust step offsets relative to the chapter start (including intro card).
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
		"-crf", "23",
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", fps),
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
		Width:      targetW,
		Height:     targetH,
		Chapters:   chapters,
	}, nil
}

func encodeIntroSegment(ctx context.Context, ffmpegPath, pngPath, outPath string, dur time.Duration, fps int) error {
	sec := fmt.Sprintf("%.3f", dur.Seconds())
	return runFFmpeg(
		ctx,
		ffmpegPath,
		"-y",
		"-loop", "1",
		"-t", sec,
		"-i", pngPath,
		"-vf", fmt.Sprintf("fps=%d,format=yuv420p", fps),
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "23",
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", fps),
		outPath,
	)
}

func decorateClip(
	ctx context.Context,
	ffmpegPath, reelWork, prefix string,
	clip loadedClip,
	targetW, targetH, fps int,
	role, workflowID, title, outPath string,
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

	// Render base overlay bar (used when no step caption is active).
	baseBarImg, err := RenderOverlayBar(targetW, targetH, role, workflowID, title, "")
	if err != nil {
		return err
	}
	baseBarPNG := filepath.Join(reelWork, prefix+"_bar_base.png")
	if err := WritePNG(baseBarPNG, baseBarImg); err != nil {
		return err
	}

	inputs := []string{"-y", "-i", clip.videoPath, "-i", baseBarPNG}
	stepPNGs := make([]string, len(steps))
	for i, st := range steps {
		barImg, err := RenderOverlayBar(targetW, targetH, role, workflowID, title, st.Caption)
		if err != nil {
			return err
		}
		p := filepath.Join(reelWork, fmt.Sprintf("%s_bar_step_%02d.png", prefix, i))
		if err := WritePNG(p, barImg); err != nil {
			return err
		}
		stepPNGs[i] = p
		inputs = append(inputs, "-i", p)
	}

	// Build filter_complex graph:
	// Normalize input video to exact targetW x targetH and fps, then overlay
	// base bar before the first step (or always if no steps) and each step bar
	// over its active [start, end) window with zero double-blending.
	var filter strings.Builder
	fmt.Fprintf(&filter, "[0:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=#0f172a,setsar=1,fps=%d[v0];", targetW, targetH, targetW, targetH, fps)

	curLabel := "v0"
	if len(steps) == 0 {
		fmt.Fprintf(&filter, "[%s][1:v]overlay=0:0[vout]", curLabel)
	} else {
		firstStart := float64(steps[0].OffsetMS) / 1000.0
		if firstStart > 0.001 {
			fmt.Fprintf(&filter, "[%s][1:v]overlay=0:0:enable='lt(t,%.3f)'[vbase];", curLabel, firstStart)
			curLabel = "vbase"
		}
		clipEndSec := float64(clip.meta.DurationMS)/1000.0 + 10.0
		for i, st := range steps {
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
			inIdx := i + 2
			nextLabel := fmt.Sprintf("vs%d", i)
			if i == len(steps)-1 {
				nextLabel = "vout"
			}
			fmt.Fprintf(&filter, "[%s][%d:v]overlay=0:0:enable='between(t,%.3f,%.3f)'[%s]", curLabel, inIdx, startSec, endSec, nextLabel)
			if i < len(steps)-1 {
				filter.WriteByte(';')
			}
			curLabel = nextLabel
		}
	}

	args := append(inputs,
		"-filter_complex", filter.String(),
		"-map", "[vout]",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "23",
		"-pix_fmt", "yuv420p",
		"-r", fmt.Sprintf("%d", fps),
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
