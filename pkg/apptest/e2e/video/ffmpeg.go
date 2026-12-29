// Package video composes per-role workflow E2E clips into chaptered MP4 reels,
// renders pure-Go PNG title cards and overlays, extracts poster thumbnails,
// emits manifest.json, and generates a self-contained static HTML review gallery.
package video

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// ErrNoFFmpeg is returned when ffmpeg or ffprobe cannot be located on the host.
var ErrNoFFmpeg = errors.New("ffmpeg/ffprobe not found")

// FFmpegInstallHint returns a platform-appropriate installation command for ffmpeg.
func FFmpegInstallHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "brew install ffmpeg"
	case "windows":
		return "winget install Gyan.FFmpeg"
	default:
		return "apt-get install ffmpeg"
	}
}

// FindFFmpeg locates the ffmpeg and ffprobe binaries, checking CICADEL_FFMPEG_PATH
// and CICADEL_FFPROBE_PATH environment overrides before PATH lookup.
func FindFFmpeg() (ffmpegPath, ffprobePath string, err error) {
	ffmpegBin := strings.TrimSpace(os.Getenv("CICADEL_FFMPEG_PATH"))
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	ffmpegPath, err = exec.LookPath(ffmpegBin)
	if err != nil {
		return "", "", fmt.Errorf("%w: could not find ffmpeg (%v); install with: %s", ErrNoFFmpeg, err, FFmpegInstallHint())
	}

	ffprobeBin := strings.TrimSpace(os.Getenv("CICADEL_FFPROBE_PATH"))
	if ffprobeBin != "" {
		ffprobePath, err = exec.LookPath(ffprobeBin)
		if err != nil {
			return "", "", fmt.Errorf("%w: could not find ffprobe (%v); install with: %s", ErrNoFFmpeg, err, FFmpegInstallHint())
		}
		return ffmpegPath, ffprobePath, nil
	}

	// Prefer sibling ffprobe next to ffmpeg when available.
	siblingName := "ffprobe"
	if runtime.GOOS == "windows" {
		siblingName = "ffprobe.exe"
	}
	sibling := filepath.Join(filepath.Dir(ffmpegPath), siblingName)
	if p, lookErr := exec.LookPath(sibling); lookErr == nil {
		return ffmpegPath, p, nil
	}

	ffprobePath, err = exec.LookPath("ffprobe")
	if err != nil {
		return "", "", fmt.Errorf("%w: could not find ffprobe (%v); install with: %s", ErrNoFFmpeg, err, FFmpegInstallHint())
	}
	return ffmpegPath, ffprobePath, nil
}

// ProbeDurationMS returns the duration of videoPath in milliseconds using ffprobe.
func ProbeDurationMS(ctx context.Context, ffprobePath, videoPath string) (int64, error) {
	if ffprobePath == "" {
		var err error
		_, ffprobePath, err = FindFFmpeg()
		if err != nil {
			return 0, err
		}
	}
	cmd := exec.CommandContext(
		ctx,
		ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		videoPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ffprobe duration %s: %w (%s)", videoPath, err, strings.TrimSpace(stderr.String()))
	}
	raw := strings.TrimSpace(stdout.String())
	if raw == "" || strings.EqualFold(raw, "N/A") {
		// Fallback to stream duration.
		cmd2 := exec.CommandContext(
			ctx,
			ffprobePath,
			"-v", "error",
			"-select_streams", "v:0",
			"-show_entries", "stream=duration",
			"-of", "default=noprint_wrappers=1:nokey=1",
			videoPath,
		)
		stdout.Reset()
		stderr.Reset()
		cmd2.Stdout = &stdout
		cmd2.Stderr = &stderr
		if err := cmd2.Run(); err != nil {
			return 0, fmt.Errorf("ffprobe stream duration %s: %w (%s)", videoPath, err, strings.TrimSpace(stderr.String()))
		}
		raw = strings.TrimSpace(stdout.String())
	}
	sec, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(sec) || sec < 0 {
		return 0, fmt.Errorf("ffprobe returned invalid duration %q for %s", raw, videoPath)
	}
	return int64(math.Round(sec * 1000)), nil
}

// ProbeChapter describes a chapter marker read back via ffprobe.
type ProbeChapter struct {
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Title   string `json:"title"`
}

// StreamInfo summarizes probed video stream metadata and embedded chapters.
type StreamInfo struct {
	Codec      string         `json:"codec"`
	PixFmt     string         `json:"pix_fmt"`
	Width      int            `json:"width"`
	Height     int            `json:"height"`
	DurationMS int64          `json:"duration_ms"`
	Chapters   []ProbeChapter `json:"chapters"`
}

// ProbeStreamInfo inspects the primary video stream and embedded chapters of videoPath.
func ProbeStreamInfo(ctx context.Context, ffprobePath, videoPath string) (StreamInfo, error) {
	if ffprobePath == "" {
		var err error
		_, ffprobePath, err = FindFFmpeg()
		if err != nil {
			return StreamInfo{}, err
		}
	}
	cmd := exec.CommandContext(
		ctx,
		ffprobePath,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
		videoPath,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return StreamInfo{}, fmt.Errorf("ffprobe inspect %s: %w (%s)", videoPath, err, strings.TrimSpace(stderr.String()))
	}
	var payload struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			PixFmt    string `json:"pix_fmt"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Chapters []struct {
			StartTime string            `json:"start_time"`
			EndTime   string            `json:"end_time"`
			Tags      map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		return StreamInfo{}, fmt.Errorf("parse ffprobe JSON: %w", err)
	}
	var info StreamInfo
	for _, s := range payload.Streams {
		if s.CodecType == "video" {
			info.Codec = s.CodecName
			info.PixFmt = s.PixFmt
			info.Width = s.Width
			info.Height = s.Height
			break
		}
	}
	if d, err := strconv.ParseFloat(strings.TrimSpace(payload.Format.Duration), 64); err == nil && !math.IsNaN(d) && d >= 0 {
		info.DurationMS = int64(math.Round(d * 1000))
	}
	for _, ch := range payload.Chapters {
		startSec, _ := strconv.ParseFloat(strings.TrimSpace(ch.StartTime), 64)
		endSec, _ := strconv.ParseFloat(strings.TrimSpace(ch.EndTime), 64)
		info.Chapters = append(info.Chapters, ProbeChapter{
			StartMS: int64(math.Round(startSec * 1000)),
			EndMS:   int64(math.Round(endSec * 1000)),
			Title:   ch.Tags["title"],
		})
	}
	return info, nil
}
