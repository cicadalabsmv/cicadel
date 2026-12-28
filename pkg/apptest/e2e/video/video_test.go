package video

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderIntroCardAndOverlayBar(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		w, h int
		role string
	}{
		{"desktop_admin", 1280, 800, "admin"},
		{"tablet_manager", 768, 1024, "manager"},
		{"mobile_member", 390, 844, "member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			intro, err := RenderIntroCard(
				tc.w, tc.h,
				tc.role,
				"WF-01",
				"Create Workspace Project",
				"As an admin, I want to create a workspace project so that team members can collaborate on tasks.",
			)
			if err != nil {
				t.Fatalf("RenderIntroCard: %v", err)
			}
			if intro.Bounds().Dx() != tc.w || intro.Bounds().Dy() != tc.h {
				t.Fatalf("intro bounds = %v, want %dx%d", intro.Bounds(), tc.w, tc.h)
			}
			introBytes, err := EncodePNG(intro)
			if err != nil {
				t.Fatalf("EncodePNG intro: %v", err)
			}
			decoded, err := png.Decode(bytes.NewReader(introBytes))
			if err != nil {
				t.Fatalf("decode intro PNG: %v", err)
			}
			if decoded.Bounds().Dx() != tc.w || decoded.Bounds().Dy() != tc.h {
				t.Fatalf("decoded intro bounds = %v", decoded.Bounds())
			}

			// Overlay bar without step caption: top pixels must stay transparent.
			bar, err := RenderOverlayBar(tc.w, tc.h, tc.role, "WF-01", "Create Workspace Project", "")
			if err != nil {
				t.Fatalf("RenderOverlayBar base: %v", err)
			}
			if bar.RGBAAt(10, 10).A != 0 {
				t.Fatalf("expected transparent top pixel in overlay bar, got alpha=%d", bar.RGBAAt(10, 10).A)
			}
			if bar.RGBAAt(10, tc.h-10).A == 0 {
				t.Fatalf("expected non-transparent bottom bar pixel")
			}

			// Overlay bar with step caption.
			stepBar, err := RenderOverlayBar(tc.w, tc.h, tc.role, "WF-01", "Create Workspace Project", "Submit project creation form")
			if err != nil {
				t.Fatalf("RenderOverlayBar step: %v", err)
			}
			stepBytes, err := EncodePNG(stepBar)
			if err != nil {
				t.Fatalf("EncodePNG step bar: %v", err)
			}
			if _, err := png.Decode(bytes.NewReader(stepBytes)); err != nil {
				t.Fatalf("decode step bar PNG: %v", err)
			}
		})
	}
}

func TestBuildFFMetadataEscaping(t *testing.T) {
	t.Parallel()

	meta := buildFFMetadata([]Chapter{
		{
			WorkflowID: "WF-01",
			Title:      "Create=Project; #1\\beta",
			StartMS:    0,
			EndMS:      3500,
		},
		{
			WorkflowID: "WF-02",
			Title:      "Archive Project",
			StartMS:    3500,
			EndMS:      7200,
		},
	})

	for _, want := range []string{
		";FFMETADATA1\n",
		"[CHAPTER]\n",
		"TIMEBASE=1/1000\n",
		"START=0\n",
		"END=3500\n",
		`title=WF-01 · Create\=Project\; \#1\\beta`,
		"START=3500\n",
		"END=7200\n",
		"title=WF-02 · Archive Project\n",
	} {
		if !strings.Contains(meta, want) {
			t.Errorf("FFMETADATA missing %q in:\n%s", want, meta)
		}
	}
}

func TestRenderGalleryHTMLAndGenerateGallery(t *testing.T) {
	t.Parallel()

	m := Manifest{
		GeneratedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		Reels: []RoleReel{
			{
				Role:       "admin",
				Viewport:   "desktop",
				VideoPath:  "admin.mp4",
				PosterPath: "admin.poster.png",
				DurationMS: 5400,
				Width:      1280,
				Height:     800,
				Chapters: []Chapter{
					{
						WorkflowID: "WF-01",
						Title:      "XSS </script><script>alert(1)</script> Check",
						Role:       "admin",
						Story:      "As an admin, I want safe HTML escaping so scripts never inject.",
						SpecFile:   "workflows/admin.md",
						StartMS:    0,
						EndMS:      5400,
						DurationMS: 5400,
						PosterPath: "posters/admin-ch01.poster.png",
						Steps: []StepCaption{
							{OffsetMS: 2200, Caption: "Open dashboard"},
						},
					},
				},
			},
		},
	}

	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	if err := writeManifest(manifestPath, m); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}

	indexPath, err := GenerateGallery(manifestPath, dir)
	if err != nil {
		t.Fatalf("GenerateGallery: %v", err)
	}
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	html := string(raw)

	if strings.Contains(html, "</script><script>alert(1)") {
		t.Fatal("gallery HTML failed to escape </script> inside embedded manifest JSON")
	}
	if strings.Contains(html, "https://") || strings.Contains(html, "http://") {
		t.Fatal("gallery HTML must be self-contained with zero external CDN links")
	}
	for _, want := range []string{
		"Workflow E2E Review Gallery",
		`id="reel-video"`,
		`role="tablist"`,
		"WF-01",
		"admin.mp4",
		"Open dashboard",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("gallery HTML missing %q", want)
		}
	}
}

func TestComposeEndToEndWithFFmpeg(t *testing.T) {
	ffmpegPath, ffprobePath, err := FindFFmpeg()
	if err != nil {
		t.Skipf("skipping ffmpeg compositor test: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	clipsDir := t.TempDir()
	outDir := t.TempDir()

	// Create synthetic raw clips with ffmpeg testsrc.
	makeClip := func(base, role, wfID, title, story, chain string, steps []StepCaption) {
		t.Helper()
		videoName := base + ".mp4"
		videoPath := filepath.Join(clipsDir, videoName)
		if err := runFFmpeg(ctx, ffmpegPath,
			"-y",
			"-f", "lavfi",
			"-i", "color=c=#1e293b:s=640x400:d=1.2:r=15",
			"-c:v", "libx264",
			"-preset", "veryfast",
			"-pix_fmt", "yuv420p",
			videoPath,
		); err != nil {
			t.Fatalf("create synthetic clip %s: %v", base, err)
		}
		meta := ClipMeta{
			Role:           role,
			WorkflowID:     wfID,
			Title:          title,
			Story:          story,
			Module:         "projects",
			SpecFile:       "workflows/projects.yaml",
			LifecycleChain: chain,
			TestName:       "Test_" + base,
			Viewport:       "desktop",
			Width:          640,
			Height:         400,
			FPS:            15,
			VideoFile:      videoName,
			DurationMS:     1200,
			Steps:          steps,
			RecordedAt:     time.Now().UTC(),
		}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(clipsDir, base+".meta.json"), b, 0o644); err != nil {
			t.Fatalf("write meta %s: %v", base, err)
		}
	}

	makeClip(
		"admin__wf01__1", "admin", "WF-01", "Create Project",
		"As an admin, I want to create a project so that work is tracked.",
		"project-lifecycle",
		[]StepCaption{
			{OffsetMS: 100, Caption: "Open New Project form"},
			{OffsetMS: 600, Caption: "Submit and verify table row"},
		},
	)
	makeClip(
		"admin__wf02__2", "admin", "WF-02", "Archive Project",
		"As an admin, I want to archive a finished project.",
		"project-lifecycle",
		[]StepCaption{
			{OffsetMS: 200, Caption: "Confirm archive dialog"},
		},
	)
	makeClip(
		"member__wf03__3", "member", "WF-03", "View Dashboard",
		"As a member, I want to view my assigned workspace items.",
		"",
		[]StepCaption{
			{OffsetMS: 150, Caption: "Inspect dashboard metrics"},
		},
	)
	// Invalid/empty metadata file must be skipped gracefully.
	if err := os.WriteFile(filepath.Join(clipsDir, "broken.meta.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}

	manifest, err := Compose(ctx, ComposeOptions{
		ClipsDir:      clipsDir,
		OutDir:        outDir,
		KeepClips:     false,
		FFmpegPath:    ffmpegPath,
		FFprobePath:   ffprobePath,
		IntroDuration: 800 * time.Millisecond,
		FPS:           15,
	})
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}

	// Expect 3 reels: admin, member, lifecycle-chains.
	if len(manifest.Reels) != 3 {
		t.Fatalf("got %d reels, want 3: %+v", len(manifest.Reels), manifest.Reels)
	}

	byRole := map[string]RoleReel{}
	for _, r := range manifest.Reels {
		byRole[r.Role] = r
	}
	adminReel, ok := byRole["admin"]
	if !ok {
		t.Fatal("missing admin reel")
	}
	if len(adminReel.Chapters) != 2 {
		t.Fatalf("admin reel chapters = %d, want 2", len(adminReel.Chapters))
	}
	if adminReel.Chapters[0].WorkflowID != "WF-01" || adminReel.Chapters[1].WorkflowID != "WF-02" {
		t.Fatalf("unexpected chapter sort order: %+v", adminReel.Chapters)
	}

	// Probe merged admin.mp4 with ffprobe to verify H.264 yuv420p and embedded chapters.
	adminMP4 := filepath.Join(outDir, adminReel.VideoPath)
	info, err := ProbeStreamInfo(ctx, ffprobePath, adminMP4)
	if err != nil {
		t.Fatalf("ProbeStreamInfo admin.mp4: %v", err)
	}
	if info.Codec != "h264" {
		t.Errorf("codec = %q, want h264", info.Codec)
	}
	if info.PixFmt != "yuv420p" {
		t.Errorf("pix_fmt = %q, want yuv420p", info.PixFmt)
	}
	if len(info.Chapters) != 2 {
		t.Fatalf("embedded MP4 chapters = %d, want 2 (%+v)", len(info.Chapters), info.Chapters)
	}
	if !strings.Contains(info.Chapters[0].Title, "WF-01") || !strings.Contains(info.Chapters[1].Title, "WF-02") {
		t.Errorf("unexpected embedded chapter titles: %+v", info.Chapters)
	}

	// Verify reel and chapter posters exist and are valid PNGs.
	for _, rel := range []string{adminReel.PosterPath, adminReel.Chapters[0].PosterPath, adminReel.Chapters[1].PosterPath} {
		data, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read poster %s: %v", rel, err)
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			t.Fatalf("invalid PNG poster %s: %v", rel, err)
		}
	}

	// Verify raw clips were deleted when KeepClips is false.
	if _, err := os.Stat(filepath.Join(clipsDir, "admin__wf01__1.mp4")); !os.IsNotExist(err) {
		t.Errorf("expected raw clip to be deleted when KeepClips=false")
	}

	// Verify manifest.json & static gallery generation.
	manifestPath := filepath.Join(outDir, "manifest.json")
	indexPath, err := GenerateGallery(manifestPath, outDir)
	if err != nil {
		t.Fatalf("GenerateGallery: %v", err)
	}
	galleryBytes, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read generated gallery: %v", err)
	}
	if !strings.Contains(string(galleryBytes), "Create Project") || !strings.Contains(string(galleryBytes), "lifecycle-chains") {
		t.Errorf("generated gallery missing expected reel/chapter metadata")
	}
}
