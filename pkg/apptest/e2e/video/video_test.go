package video

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font/gofont/goregular"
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
						Story:      "As an admin, I want to inspect https://example.test/ safely.",
						SpecFile:   "workflows/admin.md",
						StartMS:    0,
						EndMS:      5400,
						DurationMS: 5400,
						PosterPath: "posters/admin-ch01.poster.png",
						Steps: []StepCaption{
							{OffsetMS: 2200, Caption: "Open dashboard"},
							{OffsetMS: 3200, Caption: "</script><img src=x onerror=alert(1)>"},
						},
					},
				},
			},
			{Role: "admin", Viewport: "iphone", VideoPath: "admin-phone.mp4"},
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

	_, data, found := strings.Cut(html, `<script id="cicadel-manifest" type="application/json">`)
	data, _, closed := strings.Cut(data, "</script>")
	if !found || !closed || strings.Contains(data, "</") || strings.Contains(html, ".innerHTML") {
		t.Fatal("gallery must embed escaped JSON and render data as text")
	}
	var embedded Manifest
	if err := json.Unmarshal([]byte(data), &embedded); err != nil {
		t.Fatalf("invalid embedded manifest: %v", err)
	}
	if !reflect.DeepEqual(embedded, m) {
		t.Fatal("escaping changed the embedded manifest")
	}
	if strings.Contains(html, "https://") || strings.Contains(html, "http://") {
		t.Fatal("gallery HTML must be self-contained with zero external CDN links")
	}
	for _, want := range []string{
		"Workflow E2E Review Gallery",
		`id="reel-video"`,
		`id="download-mp4"`,
		`id="speed-controls"`,
		`data-rate="0.5"`,
		`data-rate="2"`,
		`id="role-tabs" role="tablist"`,
		`id="viewports" role="group" aria-label="Viewport"`,
		`id="theme-toggle"`,
		`id="chapter-search"`,
		`id="loop-chapter" aria-pressed="false"`,
		`id="timeline"`,
		`id="copy-link"`,
		"2 reels · 1 chapter",
		"WF-01",
		"admin.mp4",
		"Open dashboard",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("gallery HTML missing %q", want)
		}
	}
}

func TestPointerTimelineEvaluate(t *testing.T) {
	t.Parallel()

	cx, cy := ComputeBezierControlPoint(100, 100, 500, 300)
	if math.Abs(cx-300) < 1 && math.Abs(cy-200) < 1 {
		t.Fatalf("expected curved control point offset from linear midpoint, got (%v, %v)", cx, cy)
	}

	tl := &PointerTimeline{
		Segments: []CursorSegment{
			{
				StartMS: 100,
				EndMS:   500,
				FromX:   100,
				FromY:   100,
				CtrlX:   cx,
				CtrlY:   cy,
				ToX:     500,
				ToY:     300,
				Style:   PointerHand,
			},
		},
		Clicks: []ClickEvent{
			{
				AtMS:       520,
				ReleaseMS:  610,
				X:          500,
				Y:          300,
				DurationMS: 420,
			},
		},
		Highlights: []HighlightEvent{
			{
				StartMS: 500,
				EndMS:   880,
				Box:     Rect{X: 460, Y: 280, W: 80, H: 40},
			},
		},
	}

	// Before first segment: invisible.
	if st := tl.Evaluate(50); st.Visible {
		t.Fatalf("expected cursor invisible before first segment, got %+v", st)
	}

	// Mid-glide at 300ms (t=0.5 -> u=0.5): should lie on Bezier curve away from linear midpoint.
	mid := tl.Evaluate(300)
	if !mid.Visible || mid.Style != PointerHand || mid.Pressed {
		t.Fatalf("unexpected mid-glide state: %+v", mid)
	}
	wantX, wantY := EvalQuadBezier(100, 100, cx, cy, 500, 300, CubicEaseInOut(0.5))
	if math.Abs(mid.X-wantX) > 0.01 || math.Abs(mid.Y-wantY) > 0.01 {
		t.Fatalf("mid-glide pos = (%v,%v), want (%v,%v)", mid.X, mid.Y, wantX, wantY)
	}
	if mid.Opacity != 1.0 {
		t.Fatalf("mid-glide opacity = %v, want 1.0", mid.Opacity)
	}

	// During click press (560ms): Pressed=true, active ripple and active highlight.
	clickSt := tl.Evaluate(560)
	if !clickSt.Visible || !clickSt.Pressed {
		t.Fatalf("expected pressed state at 560ms, got %+v", clickSt)
	}
	if math.Abs(clickSt.X-500) > 0.01 || math.Abs(clickSt.Y-300) > 0.01 {
		t.Fatalf("post-glide pos = (%v,%v), want (500,300)", clickSt.X, clickSt.Y)
	}
	if len(clickSt.Ripples) != 1 || clickSt.Ripples[0].Progress <= 0 || clickSt.Ripples[0].Progress >= 1 {
		t.Fatalf("unexpected ripples at 560ms: %+v", clickSt.Ripples)
	}
	if len(clickSt.Highlights) != 1 || clickSt.Highlights[0].Alpha <= 0.5 {
		t.Fatalf("unexpected highlights at 560ms: %+v", clickSt.Highlights)
	}

	// After release (700ms): not pressed, ripple still expanding, highlight fading.
	afterRel := tl.Evaluate(700)
	if afterRel.Pressed {
		t.Fatalf("expected Pressed=false after ReleaseMS, got %+v", afterRel)
	}
	if len(afterRel.Ripples) != 1 {
		t.Fatalf("expected active ripple at 700ms, got %+v", afterRel.Ripples)
	}

	// After ripple & highlight complete (1200ms): cursor remains visible at target, no active effects.
	done := tl.Evaluate(1200)
	if !done.Visible || done.Pressed || len(done.Ripples) != 0 || len(done.Highlights) != 0 {
		t.Fatalf("unexpected settled state at 1200ms: %+v", done)
	}
}

func TestCompositePointerFrame(t *testing.T) {
	t.Parallel()

	countDiffPixels := func(a, b *image.RGBA) int {
		diff := 0
		for i := 0; i < len(a.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				diff++
			}
		}
		return diff
	}

	makeBase := func() *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 200, 160))
		bg := color.RGBA{R: 248, G: 250, B: 252, A: 255}
		for y := 0; y < 160; y++ {
			for x := 0; x < 200; x++ {
				img.SetRGBA(x, y, bg)
			}
		}
		return img
	}

	accent := RoleAccentColor("admin")
	base := makeBase()

	for _, style := range []PointerStyle{PointerArrow, PointerHand, PointerText} {
		normal := makeBase()
		CompositePointerFrame(normal, CursorState{
			Visible: true,
			Opacity: 1.0,
			X:       80,
			Y:       70,
			Style:   style,
		}, accent)
		if n := countDiffPixels(base, normal); n < 30 {
			t.Errorf("style %q drew too few pixels: %d", style, n)
		}

		pressed := makeBase()
		CompositePointerFrame(pressed, CursorState{
			Visible: true,
			Opacity: 1.0,
			X:       80,
			Y:       70,
			Style:   style,
			Pressed: true,
		}, accent)
		if n := countDiffPixels(normal, pressed); n == 0 {
			t.Errorf("style %q pressed state did not differ from normal sprite", style)
		}
	}

	// Verify ripple + highlight draw additional pixels around the target.
	cursorOnly := makeBase()
	CompositePointerFrame(cursorOnly, CursorState{
		Visible: true,
		Opacity: 1.0,
		X:       100,
		Y:       80,
		Style:   PointerHand,
	}, accent)

	withEffects := makeBase()
	CompositePointerFrame(withEffects, CursorState{
		Visible: true,
		Opacity: 1.0,
		X:       100,
		Y:       80,
		Style:   PointerHand,
		Ripples: []ActiveRipple{{X: 100, Y: 80, Progress: 0.35}},
		Highlights: []ActiveHighlight{{
			Box:   Rect{X: 60, Y: 60, W: 80, H: 40},
			Alpha: 0.9,
		}},
	}, accent)
	if n := countDiffPixels(cursorOnly, withEffects); n < 80 {
		t.Errorf("expected ripple + highlight to modify >80 pixels beyond cursor, got %d", n)
	}
}

func TestComputeDropdownLayout(t *testing.T) {
	t.Parallel()

	fourOpts := []DropdownOption{
		{Label: "Low"},
		{Label: "Medium", Selected: true},
		{Label: "High"},
		{Label: "Urgent"},
	}

	// 1. Default placement below anchor, matching anchor width (>160px).
	anchor := Rect{X: 300, Y: 200, W: 240, H: 40}
	lay := ComputeDropdownLayout(1280, 800, anchor, fourOpts, 2)
	if lay.OpenAbove {
		t.Fatalf("expected menu to open below anchor, got OpenAbove=true")
	}
	if lay.Menu.X != 300 || lay.Menu.W != 240 {
		t.Fatalf("unexpected menu X/W: %+v", lay.Menu)
	}
	if math.Abs(lay.Menu.Y-(anchor.Y+anchor.H+4)) > 0.01 {
		t.Fatalf("menu Y = %v, want %v", lay.Menu.Y, anchor.Y+anchor.H+4)
	}
	if lay.VisibleCount != 4 || len(lay.RowRects) != 4 || lay.TargetRowIndex != 2 {
		t.Fatalf("unexpected visible rows: count=%d len=%d target=%d", lay.VisibleCount, len(lay.RowRects), lay.TargetRowIndex)
	}
	cx, cy := lay.TargetRowCenter()
	row2 := lay.RowRects[2]
	if math.Abs(cx-(row2.X+row2.W*0.5)) > 0.01 || math.Abs(cy-(row2.Y+row2.H*0.5)) > 0.01 {
		t.Fatalf("TargetRowCenter = (%v,%v), want center of %+v", cx, cy, row2)
	}

	// 2. Flip above when near bottom edge of viewport.
	bottomAnchor := Rect{X: 200, Y: 720, W: 200, H: 40}
	layUp := ComputeDropdownLayout(1280, 800, bottomAnchor, fourOpts, 1)
	if !layUp.OpenAbove {
		t.Fatalf("expected menu near bottom edge to flip above anchor, got %+v", layUp)
	}
	if layUp.Menu.Y+layUp.Menu.H > bottomAnchor.Y-3.9 {
		t.Fatalf("flipped menu overlaps anchor: menu=%+v anchor=%+v", layUp.Menu, bottomAnchor)
	}

	// 3. >8 options windowing centered cleanly around targetIdx.
	manyOpts := make([]DropdownOption, 14)
	for i := range manyOpts {
		manyOpts[i] = DropdownOption{Label: "Option " + string(rune('A'+i))}
	}
	layMany := ComputeDropdownLayout(1280, 800, anchor, manyOpts, 9)
	if layMany.VisibleCount != 8 || len(layMany.RowRects) != 8 {
		t.Fatalf("expected max 8 visible rows, got %d", layMany.VisibleCount)
	}
	if layMany.WindowStart+layMany.TargetRowIndex != 9 {
		t.Fatalf("windowed target mismatch: start=%d row=%d want 9", layMany.WindowStart, layMany.TargetRowIndex)
	}
	if layMany.WindowStart <= 0 || layMany.WindowStart+layMany.VisibleCount >= len(manyOpts) {
		t.Fatalf("expected centered window for targetIdx=9 of 14, got start=%d count=%d", layMany.WindowStart, layMany.VisibleCount)
	}

	// 4. Narrow anchor enforces min width 160px and clamps within 8px viewport margins.
	edgeAnchor := Rect{X: 310, Y: 100, W: 100, H: 36}
	layClamp := ComputeDropdownLayout(390, 844, edgeAnchor, fourOpts, 0)
	if layClamp.Menu.W < 160 {
		t.Fatalf("expected min width 160, got %v", layClamp.Menu.W)
	}
	if layClamp.Menu.X < 8 || layClamp.Menu.X+layClamp.Menu.W > 390-8+0.01 {
		t.Fatalf("menu not clamped within viewport 8px margin: %+v", layClamp.Menu)
	}
}

func TestPointerTimelineDropdownEvaluate(t *testing.T) {
	t.Parallel()

	anchor := Rect{X: 300, Y: 200, W: 240, H: 40}
	opts := []DropdownOption{
		{Label: "Low"},
		{Label: "Medium", Selected: true},
		{Label: "Disabled", Disabled: true},
		{Label: "High"},
	}
	lay := ComputeDropdownLayout(1280, 800, anchor, opts, 3)

	// Glide vertically from row 0 center to row 3 center over [300, 600].
	r0Y := lay.RowRects[0].Y + lay.RowRects[0].H*0.5
	r3Y := lay.RowRects[3].Y + lay.RowRects[3].H*0.5
	midX := lay.Menu.X + lay.Menu.W*0.5

	tl := &PointerTimeline{
		Segments: []CursorSegment{
			{
				StartMS: 300,
				EndMS:   600,
				FromX:   midX,
				FromY:   r0Y,
				CtrlX:   midX,
				CtrlY:   (r0Y + r3Y) * 0.5,
				ToX:     midX,
				ToY:     r3Y,
				Style:   PointerHand,
			},
		},
		Dropdowns: []DropdownEvent{
			{
				OpenMS:      200,
				CloseMS:     800,
				Anchor:      anchor,
				Options:     opts,
				TargetIndex: 3,
				Dark:        false,
				ViewportW:   1280,
				ViewportH:   800,
			},
		},
	}

	// JSON round-trip check.
	encoded, err := json.Marshal(tl)
	if err != nil {
		t.Fatalf("marshal PointerTimeline: %v", err)
	}
	var decoded PointerTimeline
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal PointerTimeline: %v", err)
	}
	if len(decoded.Dropdowns) != 1 || decoded.Dropdowns[0].TargetIndex != 3 || len(decoded.Dropdowns[0].Options) != 4 {
		t.Fatalf("unexpected decoded dropdowns: %+v", decoded.Dropdowns)
	}

	// LastEventMS includes the 100ms close fade tail.
	if got := tl.LastEventMS(); got < 900 {
		t.Fatalf("LastEventMS = %d, want >= 900", got)
	}

	// Before open: no active dropdown.
	if st := tl.Evaluate(150); len(st.Dropdowns) != 0 {
		t.Fatalf("expected 0 dropdowns before OpenMS, got %+v", st.Dropdowns)
	}

	// Mid-open fade (265ms -> halfway through 130ms open): 0 < OpenProgress < 1.
	opening := tl.Evaluate(265)
	if len(opening.Dropdowns) != 1 || opening.Dropdowns[0].OpenProgress <= 0.1 || opening.Dropdowns[0].OpenProgress >= 0.99 {
		t.Fatalf("unexpected mid-open dropdown state: %+v", opening.Dropdowns)
	}

	// At 305ms (cursor on row 0): fully open and HoverIndex == 0.
	atRow0 := tl.Evaluate(340)
	if len(atRow0.Dropdowns) != 1 || atRow0.Dropdowns[0].OpenProgress != 1.0 || atRow0.Dropdowns[0].HoverIndex != 0 {
		t.Fatalf("expected open dropdown hovering row 0 at 340ms, got %+v", atRow0.Dropdowns)
	}

	// At 620ms (cursor at row 3 target): HoverIndex == 3.
	atRow3 := tl.Evaluate(620)
	if len(atRow3.Dropdowns) != 1 || atRow3.Dropdowns[0].HoverIndex != 3 {
		t.Fatalf("expected HoverIndex=3 at 620ms, got %+v", atRow3.Dropdowns)
	}

	// Mid-close fade (850ms): Closing=true and OpenProgress fading down.
	closing := tl.Evaluate(850)
	if len(closing.Dropdowns) != 1 || !closing.Dropdowns[0].Closing || closing.Dropdowns[0].OpenProgress <= 0.05 || closing.Dropdowns[0].OpenProgress >= 0.9 {
		t.Fatalf("unexpected closing dropdown state at 850ms: %+v", closing.Dropdowns)
	}

	// After close fade completes (950ms): gone.
	if st := tl.Evaluate(950); len(st.Dropdowns) != 0 {
		t.Fatalf("expected 0 dropdowns after close fade, got %+v", st.Dropdowns)
	}
}

func TestCompositePointerFrameDropdownLightDarkAndLayering(t *testing.T) {
	t.Parallel()

	countDiff := func(a, b *image.RGBA) int {
		diff := 0
		for i := 0; i < len(a.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				diff++
			}
		}
		return diff
	}

	makeCanvas := func(bg color.RGBA) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 480, 360))
		for y := 0; y < 360; y++ {
			for x := 0; x < 480; x++ {
				img.SetRGBA(x, y, bg)
			}
		}
		return img
	}

	anchor := Rect{X: 100, Y: 40, W: 220, H: 38}
	opts := []DropdownOption{
		{Label: "Low"},
		{Label: "Medium", Selected: true},
		{Label: "High Priority Option With A Very Long Label That Truncates"},
		{Label: "Disabled", Disabled: true},
	}
	lay := ComputeDropdownLayout(480, 360, anchor, opts, 2)
	tx, ty := lay.TargetRowCenter()
	accent := RoleAccentColor("admin")

	for _, dark := range []bool{false, true} {
		bg := color.RGBA{R: 241, G: 245, B: 249, A: 255}
		if dark {
			bg = color.RGBA{R: 15, G: 23, B: 42, A: 255}
		}
		base := makeCanvas(bg)

		ddOnly := makeCanvas(bg)
		CompositePointerFrame(ddOnly, CursorState{
			Dropdowns: []ActiveDropdown{
				{
					OpenProgress: 1.0,
					Anchor:       anchor,
					Options:      opts,
					TargetIndex:  2,
					HoverIndex:   2,
					Dark:         dark,
				},
			},
		}, accent)

		if n := countDiff(base, ddOnly); n < 4000 {
			t.Errorf("dark=%v: expected dropdown to draw >4000 pixels, got %d", dark, n)
		}

		withCursorAndRipple := makeCanvas(bg)
		CompositePointerFrame(withCursorAndRipple, CursorState{
			Visible: true,
			Opacity: 1.0,
			X:       tx,
			Y:       ty,
			Style:   PointerHand,
			Ripples: []ActiveRipple{{X: tx, Y: ty, Progress: 0.3}},
			Dropdowns: []ActiveDropdown{
				{
					OpenProgress: 1.0,
					Anchor:       anchor,
					Options:      opts,
					TargetIndex:  2,
					HoverIndex:   2,
					Dark:         dark,
				},
			},
		}, accent)

		if n := countDiff(ddOnly, withCursorAndRipple); n < 80 {
			t.Errorf("dark=%v: expected cursor + ripple to composite on top of dropdown (>80 changed pixels), got %d", dark, n)
		}
	}
}

func TestRenderMinimalStepOverlayAndBrowserFrame(t *testing.T) {
	t.Parallel()

	// Empty caption yields fully transparent image.
	empty, err := RenderMinimalStepOverlay(640, 400, "admin", "   ")
	if err != nil {
		t.Fatalf("RenderMinimalStepOverlay empty: %v", err)
	}
	if empty.RGBAAt(320, 370).A != 0 {
		t.Fatalf("expected transparent image for empty caption")
	}

	// Non-empty caption draws a floating bottom-center pill while leaving top clear.
	pill, err := RenderMinimalStepOverlay(1280, 800, "member", "Create project and verify row")
	if err != nil {
		t.Fatalf("RenderMinimalStepOverlay: %v", err)
	}
	if pill.RGBAAt(640, 20).A != 0 || pill.RGBAAt(20, 760).A != 0 {
		t.Fatalf("minimal step pill should leave top and outer bottom edges unobstructed")
	}
	if pill.RGBAAt(640, 760).A == 0 {
		t.Fatalf("expected visible bottom-center pill pixels in minimal overlay")
	}

	// BrowserFrameLayout + RenderBrowserFrame across desktop, tablet, mobile.
	for _, tc := range []struct {
		name string
		w, h int
	}{
		{"desktop", 1280, 800},
		{"tablet", 768, 1024},
		{"mobile", 390, 844},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cw, ch, vpX, vpY, vpW, vpH := BrowserFrameLayout(tc.w, tc.h)
			if cw%2 != 0 || ch%2 != 0 || vpW%2 != 0 || vpH%2 != 0 {
				t.Fatalf("expected even dimensions, got canvas=%dx%d vp=%dx%d", cw, ch, vpW, vpH)
			}
			frame, err := RenderBrowserFrame(cw, ch, vpX, vpY, vpW, vpH, "admin", "WF-01 · Showcase Demo")
			if err != nil {
				t.Fatalf("RenderBrowserFrame: %v", err)
			}
			encoded, err := EncodePNG(frame)
			if err != nil {
				t.Fatalf("EncodePNG frame: %v", err)
			}
			if _, err := png.Decode(bytes.NewReader(encoded)); err != nil {
				t.Fatalf("decode frame PNG: %v", err)
			}

			fg, err := RenderBrowserFrameForeground(frame, vpX, vpY, vpW, vpH)
			if err != nil {
				t.Fatalf("RenderBrowserFrameForeground: %v", err)
			}
			if fg.RGBAAt(vpX+vpW/2, vpY+vpH/2).A != 0 {
				t.Fatalf("expected transparent viewport interior in browser frame foreground mask")
			}
			if fg.RGBAAt(vpX, vpY+vpH-1).A == 0 || fg.RGBAAt(vpX+vpW-1, vpY+vpH-1).A == 0 {
				t.Fatalf("expected opaque rounded corner mask pixels at bottom viewport corners")
			}
		})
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

func TestComposePresentationModesWithFFmpeg(t *testing.T) {
	ffmpegPath, ffprobePath, err := FindFFmpeg()
	if err != nil {
		t.Skipf("skipping ffmpeg presentation modes test: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	makeSourceClipsDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		videoPath := filepath.Join(dir, "admin__wf01__1.mp4")
		if err := runFFmpeg(ctx, ffmpegPath,
			"-y",
			"-f", "lavfi",
			"-i", "color=c=#334155:s=640x400:d=1.1:r=24",
			"-c:v", "libx264",
			"-preset", "veryfast",
			"-pix_fmt", "yuv420p",
			videoPath,
		); err != nil {
			t.Fatalf("create synthetic clip: %v", err)
		}
		meta := ClipMeta{
			Role:          "admin",
			WorkflowID:    "WF-01",
			Title:         "Showcase Flow",
			Story:         "As an admin, I want showcase reels so demos look clean.",
			Viewport:      "desktop",
			Width:         640,
			Height:        400,
			FPS:           24,
			Profile:       "showcase",
			CursorEnabled: true,
			VideoFile:     "admin__wf01__1.mp4",
			DurationMS:    1100,
			Steps: []StepCaption{
				{OffsetMS: 120, Caption: "Open workspace"},
				{OffsetMS: 600, Caption: "Confirm changes"},
			},
			RecordedAt: time.Now().UTC(),
		}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(dir, "admin__wf01__1.meta.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	cases := []struct {
		name      string
		opts      ComposeOptions
		wantIntro bool
	}{
		{
			name: "minimal_with_browser_frame",
			opts: ComposeOptions{
				Profile:      "showcase",
				Overlay:      "minimal",
				BrowserFrame: true,
			},
			wantIntro: true,
		},
		{
			name: "minimal_no_intro",
			opts: ComposeOptions{
				Profile:      "showcase",
				Overlay:      "minimal",
				BrowserFrame: true,
				NoIntro:      true,
			},
			wantIntro: false,
		},
		{
			name: "clean_no_overlays",
			opts: ComposeOptions{
				Profile: "review",
				Overlay: "clean",
			},
			wantIntro: false,
		},
		{
			name: "review_no_intro",
			opts: ComposeOptions{
				Profile: "review",
				Overlay: "review",
				NoIntro: true,
			},
			wantIntro: false,
		},
		{
			name: "light_minimal_branded",
			opts: ComposeOptions{
				Profile:      "showcase",
				Overlay:      "minimal",
				BrowserFrame: true,
				Theme: Theme{
					Preset:      ThemePresetLight,
					FrameStyle:  FrameStyleMinimal,
					Accent:      "#0ea5e9",
					BrandName:   "Launchpad",
					BrandURL:    "app.launchpad.dev",
					CursorScale: 1.25,
				},
			},
			wantIntro: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clipsDir := makeSourceClipsDir(t)
			outDir := t.TempDir()
			opts := tc.opts
			opts.ClipsDir = clipsDir
			opts.OutDir = outDir
			opts.FFmpegPath = ffmpegPath
			opts.FFprobePath = ffprobePath
			opts.FPS = 15

			manifest, err := Compose(ctx, opts)
			if err != nil {
				t.Fatalf("Compose(%s): %v", tc.name, err)
			}
			if len(manifest.Reels) != 1 || len(manifest.Reels[0].Chapters) != 1 {
				t.Fatalf("unexpected manifest for %s: %+v", tc.name, manifest)
			}
			ch := manifest.Reels[0].Chapters[0]
			if tc.wantIntro && ch.IntroMS <= 0 {
				t.Errorf("%s: IntroMS = %d, want > 0", tc.name, ch.IntroMS)
			}
			if !tc.wantIntro && ch.IntroMS != 0 {
				t.Errorf("%s: IntroMS = %d, want 0", tc.name, ch.IntroMS)
			}

			mp4 := filepath.Join(outDir, manifest.Reels[0].VideoPath)
			info, err := ProbeStreamInfo(ctx, ffprobePath, mp4)
			if err != nil {
				t.Fatalf("ProbeStreamInfo %s: %v", tc.name, err)
			}
			if info.Codec != "h264" || info.PixFmt != "yuv420p" {
				t.Errorf("%s stream = %s/%s, want h264/yuv420p", tc.name, info.Codec, info.PixFmt)
			}
			if len(info.Chapters) != 1 {
				t.Errorf("%s embedded chapters = %d, want 1", tc.name, len(info.Chapters))
			}
		})
	}
}

func TestTrueTypeFontsAndCustomFontErrors(t *testing.T) {
	t.Parallel()

	// Proportional font check: narrow glyphs must measure strictly narrower than wide glyphs.
	face := mustGetFace("", fontRoleRegular, 18)
	if wI, wW := face.measurePx("iiii"), face.measurePx("WWWW"); wI >= wW {
		t.Fatalf("expected proportional font width (iiii=%d < WWWW=%d)", wI, wW)
	}

	// Wrap and truncate checks.
	lines := face.wrap("One two three four five six seven eight nine ten", 120)
	if len(lines) < 2 {
		t.Fatalf("expected wrapped lines, got %v", lines)
	}
	trunc := face.truncate("A very long workflow caption that definitely needs truncation", 100)
	if !strings.HasSuffix(trunc, "\u2026") {
		t.Fatalf("expected ellipsis suffix on truncated text, got %q", trunc)
	}
	if face.measurePx(trunc) > 102 {
		t.Fatalf("truncated text %q width %d exceeds max 100", trunc, face.measurePx(trunc))
	}

	// Empty font path is valid.
	if err := ValidateFontPath(""); err != nil {
		t.Fatalf("ValidateFontPath empty: %v", err)
	}

	// Missing font path returns actionable error.
	missingPath := filepath.Join(t.TempDir(), "does-not-exist.ttf")
	if err := ValidateFontPath(missingPath); err == nil {
		t.Fatal("expected error for missing font path")
	}
	if _, err := RenderIntroCardWithTheme(640, 400, "admin", "WF-01", "Title", "Story", Theme{FontPath: missingPath}); err == nil {
		t.Fatal("expected RenderIntroCardWithTheme to fail on missing custom font")
	}

	// Corrupt font file returns parse error.
	badFont := filepath.Join(t.TempDir(), "corrupt.ttf")
	if err := os.WriteFile(badFont, []byte("not a font"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFontPath(badFont); err == nil {
		t.Fatal("expected error for corrupt font file")
	}

	// Valid custom TTF loads and renders cleanly across overlays.
	validFont := filepath.Join(t.TempDir(), "custom.ttf")
	if err := os.WriteFile(validFont, goregular.TTF, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateFontPath(validFont); err != nil {
		t.Fatalf("ValidateFontPath valid TTF: %v", err)
	}
	theme := Theme{
		Preset:    ThemePresetLight,
		BrandName: "Acme Studio",
		FontPath:  validFont,
	}
	if _, err := RenderIntroCardWithTheme(800, 500, "admin", "WF-01", "Custom Font Intro", "As an admin, I want custom brand typography so videos match our design system.", theme); err != nil {
		t.Fatalf("RenderIntroCardWithTheme custom font: %v", err)
	}
	if _, err := RenderOverlayBarWithTheme(800, 500, "admin", "WF-01", "Custom Font", "Step caption", theme); err != nil {
		t.Fatalf("RenderOverlayBarWithTheme custom font: %v", err)
	}
	if _, err := RenderMinimalStepOverlayWithTheme(800, 500, "admin", "Floating step caption", theme); err != nil {
		t.Fatalf("RenderMinimalStepOverlayWithTheme custom font: %v", err)
	}
}

func TestThemePresetsHexParsingFileLoadingAndMerge(t *testing.T) {
	t.Parallel()

	// All 5 presets resolve cleanly with expected light/dark modes.
	presets := []struct {
		name string
		dark bool
	}{
		{ThemePresetSlate, true},
		{ThemePresetLight, false},
		{ThemePresetMidnight, true},
		{ThemePresetSunset, true},
		{ThemePresetEmerald, true},
	}
	for _, tc := range presets {
		got, err := ParseThemePreset(tc.name)
		if err != nil || got != tc.name {
			t.Fatalf("ParseThemePreset(%q) = (%q, %v)", tc.name, got, err)
		}
		rt := ResolveTheme(Theme{Preset: tc.name}, "admin")
		if rt.Dark != tc.dark {
			t.Errorf("preset %q Dark = %v, want %v", tc.name, rt.Dark, tc.dark)
		}
		if _, err := RenderIntroCardWithTheme(640, 400, "admin", "WF-01", "Preset "+tc.name, "As an admin, I want themed intro cards so demos match our brand.", Theme{Preset: tc.name}); err != nil {
			t.Fatalf("RenderIntroCardWithTheme(%s): %v", tc.name, err)
		}
	}
	if _, err := ParseThemePreset("neon"); err == nil {
		t.Fatal("expected invalid preset error")
	}

	// Hex color and backdrop parsing.
	c, err := ParseHexColor("#0ea5e9")
	if err != nil || c != (color.RGBA{R: 14, G: 165, B: 233, A: 255}) {
		t.Fatalf("ParseHexColor(#0ea5e9) = (%+v, %v)", c, err)
	}
	if c2, err := ParseHexColor("0EA5E9"); err != nil || c2 != c {
		t.Fatalf("ParseHexColor(0EA5E9) = (%+v, %v)", c2, err)
	}
	for _, bad := range []string{"", "#fff", "#12345", "zzzzzz", "#1234567"} {
		if _, err := ParseHexColor(bad); err == nil {
			t.Errorf("ParseHexColor(%q) expected error", bad)
		}
	}
	sHex, eHex, err := ParseBackdropColors("#112233,#445566")
	if err != nil || sHex != "#112233" || eHex != "#445566" {
		t.Fatalf("ParseBackdropColors pair = (%q, %q, %v)", sHex, eHex, err)
	}
	sHex, eHex, err = ParseBackdropColors("#abcdef")
	if err != nil || sHex != "#abcdef" || eHex != "#abcdef" {
		t.Fatalf("ParseBackdropColors single = (%q, %q, %v)", sHex, eHex, err)
	}
	if _, _, err := ParseBackdropColors("#111111,#222222,#333333"); err == nil {
		t.Fatal("expected error for 3 backdrop colors")
	}

	// LoadThemeFile with relative font_path resolution and MergeTheme CLI override.
	dir := t.TempDir()
	fontPath := filepath.Join(dir, "brand.ttf")
	if err := os.WriteFile(fontPath, goregular.TTF, 0o644); err != nil {
		t.Fatal(err)
	}
	themePath := filepath.Join(dir, "theme.json")
	themeJSON := `{
		"preset": "sunset",
		"accent": "#0ea5e9",
		"backdrop_start": "#101828",
		"backdrop_end": "#1d2939",
		"frame_style": "browser",
		"brand_name": "Launchpad",
		"brand_url": "app.launchpad.dev",
		"hide_footer": true,
		"font_path": "brand.ttf",
		"cursor_scale": 1.35
	}`
	if err := os.WriteFile(themePath, []byte(themeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadThemeFile(themePath)
	if err != nil {
		t.Fatalf("LoadThemeFile: %v", err)
	}
	if loaded.Preset != "sunset" || loaded.FrameStyle != "browser" || loaded.BrandName != "Launchpad" || loaded.BrandURL != "app.launchpad.dev" || !loaded.HideFooter || loaded.CursorScale != 1.35 {
		t.Fatalf("unexpected loaded theme: %+v", loaded)
	}
	if loaded.FontPath != fontPath {
		t.Fatalf("expected relative font_path resolved to %q, got %q", fontPath, loaded.FontPath)
	}

	merged := MergeTheme(loaded, Theme{Preset: ThemePresetLight, Accent: "#10b981", CursorScale: 1.5})
	if merged.Preset != ThemePresetLight || merged.Accent != "#10b981" || merged.CursorScale != 1.5 || merged.BrandName != "Launchpad" || !merged.HideFooter {
		t.Fatalf("unexpected merged theme: %+v", merged)
	}

	// HideFooter omits footer drawing compared to BrandName footer.
	withFooter, err := RenderIntroCardWithTheme(800, 500, "admin", "WF-01", "Footer Check", "Story text.", Theme{BrandName: "Launchpad"})
	if err != nil {
		t.Fatal(err)
	}
	noFooter, err := RenderIntroCardWithTheme(800, 500, "admin", "WF-01", "Footer Check", "Story text.", Theme{BrandName: "Launchpad", HideFooter: true})
	if err != nil {
		t.Fatal(err)
	}
	diffBottom := 0
	for y := 440; y < 500; y++ {
		for x := 0; x < 800; x++ {
			if withFooter.RGBAAt(x, y) != noFooter.RGBAAt(x, y) {
				diffBottom++
			}
		}
	}
	if diffBottom < 50 {
		t.Fatalf("expected HideFooter=true to omit footer pixels (bottom diff=%d)", diffBottom)
	}

	// Invalid theme file errors.
	badThemePath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badThemePath, []byte(`{"cursor_scale": 4.0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadThemeFile(badThemePath); err == nil {
		t.Fatal("expected error for out-of-range cursor_scale in theme file")
	}
}

func TestFrameStylesAndMinimalLayout(t *testing.T) {
	t.Parallel()

	if _, err := ParseFrameStyle("windows95"); err == nil {
		t.Fatal("expected error for invalid frame style")
	}

	// Minimal frame style has zero top title bar: symmetric vertical centering.
	cw, ch, vpX, vpY, vpW, vpH := BrowserFrameLayoutWithTheme(1280, 800, Theme{FrameStyle: FrameStyleMinimal})
	if cw%2 != 0 || ch%2 != 0 || vpW%2 != 0 || vpH%2 != 0 {
		t.Fatalf("minimal layout dimensions must be even: canvas=%dx%d vp=%dx%d", cw, ch, vpW, vpH)
	}
	if math.Abs(float64(vpX)-float64(cw-vpW)/2.0) > 1.0 || math.Abs(float64(vpY)-float64(ch-vpH)/2.0) > 1.0 {
		t.Fatalf("expected symmetric padding in minimal frame (no title bar), got canvas=%dx%d vp=(%d,%d %dx%d)", cw, ch, vpX, vpY, vpW, vpH)
	}

	// Compare against macOS/browser frame which reserves top title bar space.
	_, chM, _, vpYM, _, vpHM := BrowserFrameLayoutWithTheme(1280, 800, Theme{FrameStyle: FrameStyleMacOS})
	if vpYM <= (chM-vpHM)/2+10 {
		t.Fatalf("expected macos frame to reserve title bar above viewport: ch=%d vpY=%d vpH=%d", chM, vpYM, vpHM)
	}

	for _, style := range []string{FrameStyleMacOS, FrameStyleMinimal, FrameStyleBrowser} {
		for _, preset := range []string{ThemePresetSlate, ThemePresetLight} {
			theme := Theme{
				Preset:     preset,
				FrameStyle: style,
				Accent:     "#0ea5e9",
				BrandURL:   "app.launchpad.dev",
			}
			cw, ch, vx, vy, vw, vh := BrowserFrameLayoutWithTheme(960, 600, theme)
			bg, err := RenderBrowserFrameWithTheme(cw, ch, vx, vy, vw, vh, "admin", "WF-01", theme)
			if err != nil {
				t.Fatalf("RenderBrowserFrameWithTheme(%s/%s): %v", style, preset, err)
			}
			fg, err := RenderBrowserFrameForegroundWithTheme(bg, vx, vy, vw, vh, theme)
			if err != nil {
				t.Fatalf("RenderBrowserFrameForegroundWithTheme(%s/%s): %v", style, preset, err)
			}
			if fg.RGBAAt(vx+vw/2, vy+vh/2).A != 0 {
				t.Errorf("%s/%s: viewport interior must remain transparent in foreground mask", style, preset)
			}
			if fg.RGBAAt(vx, vy+vh-1).A == 0 || fg.RGBAAt(vx+vw-1, vy+vh-1).A == 0 {
				t.Errorf("%s/%s: bottom rounded corners must be masked", style, preset)
			}
			if style == FrameStyleMinimal {
				if fg.RGBAAt(vx, vy).A == 0 || fg.RGBAAt(vx+vw-1, vy).A == 0 {
					t.Errorf("%s/%s: top rounded corners must be masked in minimal frame style", style, preset)
				}
			}
			assertPremultipliedRGBA(t, style+"/"+preset+"/fg", fg)

			pill, err := RenderMinimalStepOverlayWithTheme(960, 600, "admin", "Open the New Task form", theme)
			if err != nil {
				t.Fatalf("RenderMinimalStepOverlayWithTheme(%s/%s): %v", style, preset, err)
			}
			assertPremultipliedRGBA(t, style+"/"+preset+"/minimal_pill", pill)

			bar, err := RenderOverlayBarWithTheme(960, 600, "admin", "WF-01", "Task Board", "Step", theme)
			if err != nil {
				t.Fatalf("RenderOverlayBarWithTheme(%s/%s): %v", style, preset, err)
			}
			assertPremultipliedRGBA(t, style+"/"+preset+"/overlay_bar", bar)
		}
	}
}

func assertPremultipliedRGBA(t *testing.T, label string, img *image.RGBA) {
	t.Helper()
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.R > c.A || c.G > c.A || c.B > c.A {
				t.Fatalf("%s pixel (%d,%d) violates premultiplied RGBA invariant: %+v", label, x, y, c)
			}
		}
	}
}

func TestCursorScaleAndDropdownFontSize(t *testing.T) {
	t.Parallel()

	countNonBg := func(img *image.RGBA, bg color.RGBA) int {
		n := 0
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) != bg {
					n++
				}
			}
		}
		return n
	}

	bg := color.RGBA{R: 248, G: 250, B: 252, A: 255}
	makeImg := func() *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 200, 200))
		for y := 0; y < 200; y++ {
			for x := 0; x < 200; x++ {
				img.SetRGBA(x, y, bg)
			}
		}
		return img
	}

	// Larger CursorScale yields strictly larger cursor pixel area for every pointer style.
	for _, style := range []PointerStyle{PointerArrow, PointerHand, PointerText} {
		prev := 0
		for _, sc := range []float64{0.5, 1.0, 1.5, 2.0} {
			img := makeImg()
			CompositePointerFrameWithOptions(img, CursorState{
				Visible: true,
				Opacity: 1.0,
				X:       90,
				Y:       90,
				Style:   style,
			}, PointerCompositeOptions{
				Accent:      RoleAccentColor("admin"),
				CursorScale: sc,
			})
			cnt := countNonBg(img, bg)
			if cnt <= prev {
				t.Errorf("style %q scale %.1f pixel count %d did not increase over previous %d", style, sc, cnt, prev)
			}
			prev = cnt
		}
	}

	// DropdownEvent FontSize clamping & proportional rendering at 12px vs 20px.
	if got := clampDropdownFontSize(0); got != 14 {
		t.Fatalf("clampDropdownFontSize(0) = %v, want 14", got)
	}
	if got := clampDropdownFontSize(8); got != 11 {
		t.Fatalf("clampDropdownFontSize(8) = %v, want 11", got)
	}
	if got := clampDropdownFontSize(30); got != 22 {
		t.Fatalf("clampDropdownFontSize(30) = %v, want 22", got)
	}

	tl := &PointerTimeline{
		Dropdowns: []DropdownEvent{{
			OpenMS:      0,
			CloseMS:     500,
			Anchor:      Rect{X: 40, Y: 20, W: 220, H: 36},
			Options:     []DropdownOption{{Label: "Low"}, {Label: "High", Selected: true}},
			TargetIndex: 1,
			FontSize:    18,
			ViewportW:   400,
			ViewportH:   300,
		}},
	}
	raw, err := json.Marshal(tl)
	if err != nil {
		t.Fatal(err)
	}
	var decoded PointerTimeline
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Dropdowns) != 1 || decoded.Dropdowns[0].FontSize != 18 {
		t.Fatalf("FontSize did not round-trip: %+v", decoded.Dropdowns)
	}
	st := decoded.Evaluate(200)
	if len(st.Dropdowns) != 1 || st.Dropdowns[0].FontSize != 18 {
		t.Fatalf("ActiveDropdown.FontSize = %+v, want 18", st.Dropdowns)
	}

	renderDD := func(sz float64) *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 360, 240))
		CompositePointerFrameWithOptions(img, CursorState{
			Dropdowns: []ActiveDropdown{{
				OpenProgress: 1.0,
				Anchor:       Rect{X: 40, Y: 20, W: 220, H: 36},
				Options:      []DropdownOption{{Label: "Standard Priority"}, {Label: "Urgent Escalation", Selected: true}},
				TargetIndex:  1,
				HoverIndex:   1,
				FontSize:     sz,
			}},
		}, PointerCompositeOptions{Accent: color.RGBA{R: 14, G: 165, B: 233, A: 255}})
		return img
	}
	smallDD := renderDD(12)
	largeDD := renderDD(20)
	diff := 0
	for i := 0; i < len(smallDD.Pix); i += 4 {
		if smallDD.Pix[i] != largeDD.Pix[i] || smallDD.Pix[i+1] != largeDD.Pix[i+1] || smallDD.Pix[i+2] != largeDD.Pix[i+2] {
			diff++
		}
	}
	if diff < 200 {
		t.Fatalf("expected 12px vs 20px dropdown text to differ significantly (>200px), got %d", diff)
	}
}

func TestPhoneFramesResolveAndRender(t *testing.T) {
	t.Parallel()

	// ParseFrameStyle recognizes auto, iphone, pixel.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", FrameStyleAuto},
		{"auto", FrameStyleAuto},
		{"AUTO", FrameStyleAuto},
		{"iphone", FrameStyleIPhone},
		{"PIXEL", FrameStylePixel},
		{"macos", FrameStyleMacOS},
		{"minimal", FrameStyleMinimal},
		{"browser", FrameStyleBrowser},
	} {
		got, err := ParseFrameStyle(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseFrameStyle(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	// ResolveFrameStyle auto-selection matrix and explicit overrides.
	for _, tc := range []struct {
		style string
		vp    string
		w, h  int
		want  string
	}{
		{"", "desktop", 1280, 800, FrameStyleMacOS},
		{"auto", "tablet", 768, 1024, FrameStyleMacOS},
		{"auto", "iphone", 393, 852, FrameStyleIPhone},
		{"auto", "mobile", 390, 844, FrameStyleIPhone},
		{"", "pixel", 412, 915, FrameStylePixel},
		{"auto", "400x800", 400, 800, FrameStyleIPhone},
		{"auto", "800x400", 800, 400, FrameStyleMacOS},
		{FrameStylePixel, "iphone", 393, 852, FrameStylePixel},
		{FrameStyleIPhone, "pixel", 412, 915, FrameStyleIPhone},
		{FrameStyleMinimal, "iphone", 393, 852, FrameStyleMinimal},
		{FrameStyleMacOS, "iphone", 393, 852, FrameStyleMacOS},
	} {
		if got := ResolveFrameStyle(tc.style, tc.vp, tc.w, tc.h); got != tc.want {
			t.Errorf("ResolveFrameStyle(%q, %q, %d, %d) = %q, want %q", tc.style, tc.vp, tc.w, tc.h, got, tc.want)
		}
	}

	// Layout, rendering, and premultiplied RGBA invariants for iPhone and Pixel across dark & light presets.
	cases := []struct {
		name      string
		style     string
		targetW   int
		targetH   int
		wantVPW   int
		wantVPH   int
		wantStatH int
	}{
		{"iphone", FrameStyleIPhone, 393, 852, 394, 852, 44},
		{"pixel", FrameStylePixel, 412, 915, 412, 916, 36},
	}
	for _, tc := range cases {
		for _, preset := range []string{ThemePresetSlate, ThemePresetLight} {
			t.Run(tc.name+"_"+preset, func(t *testing.T) {
				theme := Theme{
					Preset:     preset,
					FrameStyle: tc.style,
					Accent:     "#6366f1",
					BrandName:  "Launchpad",
					BrandURL:   "app.launchpad.dev",
				}
				cw, ch, vpX, vpY, vpW, vpH := BrowserFrameLayoutWithTheme(tc.targetW, tc.targetH, theme)
				if cw%2 != 0 || ch%2 != 0 || vpW%2 != 0 || vpH%2 != 0 {
					t.Fatalf("dimensions must be even: canvas=%dx%d vp=%dx%d", cw, ch, vpW, vpH)
				}
				if vpW != tc.wantVPW || vpH != tc.wantVPH {
					t.Fatalf("expected 1:1 native viewport %dx%d, got %dx%d", tc.wantVPW, tc.wantVPH, vpW, vpH)
				}
				if cw <= vpW+100 || ch <= vpH+140 {
					t.Fatalf("expected expanded studio canvas around hardware bezel, got canvas=%dx%d for vp=%dx%d", cw, ch, vpW, vpH)
				}
				if vpY < 56+3+11+tc.wantStatH {
					t.Fatalf("vpY=%d does not leave room for padTop + bezel + statusBarH(%d)", vpY, tc.wantStatH)
				}

				bg, err := RenderBrowserFrameWithTheme(cw, ch, vpX, vpY, vpW, vpH, "public", "Launchpad", theme)
				if err != nil {
					t.Fatalf("RenderBrowserFrameWithTheme: %v", err)
				}
				assertPremultipliedRGBA(t, tc.name+"/"+preset+"/bg", bg)

				// Status bar above viewport should include dark Dynamic Island / punch-hole cutout near center.
				cutoutY := vpY - tc.wantStatH/2
				cutoutPix := bg.RGBAAt(vpX+vpW/2, cutoutY)
				if cutoutPix.R > 40 || cutoutPix.G > 40 || cutoutPix.B > 70 {
					t.Errorf("%s/%s: expected dark camera/Dynamic Island cutout at (%d,%d), got %+v", tc.name, preset, vpX+vpW/2, cutoutY, cutoutPix)
				}

				// Foreground corner mask preserves transparent interior & masks rounded bottom OLED corners.
				fg, err := RenderBrowserFrameForegroundWithTheme(bg, vpX, vpY, vpW, vpH, theme)
				if err != nil {
					t.Fatalf("RenderBrowserFrameForegroundWithTheme: %v", err)
				}
				assertPremultipliedRGBA(t, tc.name+"/"+preset+"/fg", fg)
				if fg.RGBAAt(vpX+vpW/2, vpY+vpH/2).A != 0 {
					t.Errorf("%s/%s: expected transparent viewport center in foreground mask", tc.name, preset)
				}
				if fg.RGBAAt(vpX, vpY+vpH-1).A == 0 || fg.RGBAAt(vpX+vpW-1, vpY+vpH-1).A == 0 {
					t.Errorf("%s/%s: expected rounded OLED corner mask at bottom viewport corners", tc.name, preset)
				}

				// Minimal floating step pill renders cleanly in the bottom canvas margin below the phone.
				pill, err := RenderMinimalStepOverlayWithTheme(cw, ch, "public", "Mark task complete via confirmation dialog", theme)
				if err != nil {
					t.Fatalf("RenderMinimalStepOverlayWithTheme: %v", err)
				}
				assertPremultipliedRGBA(t, tc.name+"/"+preset+"/pill", pill)
				if pill.RGBAAt(cw/2, vpY+vpH/2).A != 0 {
					t.Errorf("%s/%s: minimal step pill should leave phone screen unobstructed", tc.name, preset)
				}
				if pill.RGBAAt(cw/2, ch-40).A == 0 {
					t.Errorf("%s/%s: expected visible floating step pill in bottom canvas margin", tc.name, preset)
				}
			})
		}
	}
}

func TestComposeAutoPhoneAndDesktopFramesWithFFmpeg(t *testing.T) {
	ffmpegPath, ffprobePath, err := FindFFmpeg()
	if err != nil {
		t.Skipf("skipping ffmpeg multi-viewport compose test: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	clipsDir := t.TempDir()
	outDir := t.TempDir()

	makeClip := func(base, vp string, w, h int) {
		t.Helper()
		videoName := base + ".mp4"
		videoPath := filepath.Join(clipsDir, videoName)
		if err := runFFmpeg(ctx, ffmpegPath,
			"-y",
			"-f", "lavfi",
			"-i", fmt.Sprintf("color=c=#f8fafc:s=%dx%d:d=0.9:r=15", makeEven(w), makeEven(h)),
			"-c:v", "libx264",
			"-preset", "veryfast",
			"-pix_fmt", "yuv420p",
			videoPath,
		); err != nil {
			t.Fatalf("create synthetic clip %s: %v", base, err)
		}
		meta := ClipMeta{
			Role:       "public",
			WorkflowID: "WF-01",
			Title:      "Task Board",
			Story:      "As a visitor, I want to use the task board on any device.",
			Viewport:   vp,
			Width:      makeEven(w),
			Height:     makeEven(h),
			FPS:        15,
			Profile:    "showcase",
			VideoFile:  videoName,
			DurationMS: 900,
			Steps: []StepCaption{
				{OffsetMS: 100, Caption: "Open the task board"},
			},
			RecordedAt: time.Now().UTC(),
		}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(clipsDir, base+".meta.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	makeClip("public__wf01__desktop", "desktop", 640, 400)
	makeClip("public__wf01__iphone", "iphone", 393, 852)
	makeClip("public__wf01__pixel", "pixel", 412, 915)

	manifest, err := Compose(ctx, ComposeOptions{
		ClipsDir:     clipsDir,
		OutDir:       outDir,
		FFmpegPath:   ffmpegPath,
		FFprobePath:  ffprobePath,
		Profile:      "showcase",
		Overlay:      "minimal",
		BrowserFrame: true,
		FPS:          15,
		Theme: Theme{
			BrandName: "Launchpad",
			BrandURL:  "app.launchpad.dev",
		},
	})
	if err != nil {
		t.Fatalf("Compose multi-viewport: %v", err)
	}
	if len(manifest.Reels) != 3 {
		t.Fatalf("got %d reels, want 3: %+v", len(manifest.Reels), manifest.Reels)
	}

	wantDims := map[string][2]int{}
	dw, dh, _, _, _, _ := BrowserFrameLayoutWithTheme(640, 400, Theme{FrameStyle: FrameStyleMacOS})
	iw, ih, _, _, _, _ := BrowserFrameLayoutWithTheme(394, 852, Theme{FrameStyle: FrameStyleIPhone})
	pw, ph, _, _, _, _ := BrowserFrameLayoutWithTheme(412, 916, Theme{FrameStyle: FrameStylePixel})
	wantDims["desktop"] = [2]int{dw, dh}
	wantDims["iphone"] = [2]int{iw, ih}
	wantDims["pixel"] = [2]int{pw, ph}

	for _, reel := range manifest.Reels {
		want, ok := wantDims[reel.Viewport]
		if !ok {
			t.Fatalf("unexpected viewport reel %q", reel.Viewport)
		}
		if reel.Width != want[0] || reel.Height != want[1] {
			t.Errorf("reel %s manifest dims = %dx%d, want %dx%d", reel.Viewport, reel.Width, reel.Height, want[0], want[1])
		}
		mp4 := filepath.Join(outDir, reel.VideoPath)
		info, err := ProbeStreamInfo(ctx, ffprobePath, mp4)
		if err != nil {
			t.Fatalf("ProbeStreamInfo(%s): %v", reel.VideoPath, err)
		}
		if info.Width != want[0] || info.Height != want[1] {
			t.Errorf("reel %s ffprobe dims = %dx%d, want %dx%d", reel.Viewport, info.Width, info.Height, want[0], want[1])
		}
		if info.Codec != "h264" || info.PixFmt != "yuv420p" {
			t.Errorf("reel %s stream = %s/%s, want h264/yuv420p", reel.Viewport, info.Codec, info.PixFmt)
		}
	}
}

func TestResolveComposeConfigIntroDefaults(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		opts     ComposeOptions
		wantDur  time.Duration
		wantOver string
	}{
		{
			name:     "showcase_defaults_to_1800ms_intro",
			opts:     ComposeOptions{Profile: "showcase"},
			wantDur:  1800 * time.Millisecond,
			wantOver: "minimal",
		},
		{
			name:     "minimal_overlay_defaults_to_1800ms_intro",
			opts:     ComposeOptions{Profile: "review", Overlay: "minimal"},
			wantDur:  1800 * time.Millisecond,
			wantOver: "minimal",
		},
		{
			name:     "review_defaults_to_2200ms_intro",
			opts:     ComposeOptions{Profile: "review"},
			wantDur:  2200 * time.Millisecond,
			wantOver: "review",
		},
		{
			name:     "clean_suppresses_intro_by_default_and_override",
			opts:     ComposeOptions{Profile: "showcase", Overlay: "clean", IntroDuration: 3 * time.Second},
			wantDur:  0,
			wantOver: "clean",
		},
		{
			name:     "no_intro_suppresses_showcase_intro",
			opts:     ComposeOptions{Profile: "showcase", NoIntro: true},
			wantDur:  0,
			wantOver: "minimal",
		},
		{
			name:     "negative_intro_suppresses_intro",
			opts:     ComposeOptions{Profile: "review", IntroDuration: -time.Second},
			wantDur:  0,
			wantOver: "review",
		},
		{
			name:     "explicit_intro_duration_overrides_default",
			opts:     ComposeOptions{Profile: "showcase", IntroDuration: 3200 * time.Millisecond},
			wantDur:  3200 * time.Millisecond,
			wantOver: "minimal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := resolveComposeConfig(tc.opts, nil)
			if cfg.introDur != tc.wantDur {
				t.Errorf("introDur = %v, want %v", cfg.introDur, tc.wantDur)
			}
			if cfg.overlay != tc.wantOver {
				t.Errorf("overlay = %q, want %q", cfg.overlay, tc.wantOver)
			}
		})
	}
}

func TestRenderIntroCardChapterProgress(t *testing.T) {
	t.Parallel()

	countDiff := func(a, b *image.RGBA) int {
		diff := 0
		for i := 0; i < len(a.Pix); i += 4 {
			if a.Pix[i] != b.Pix[i] || a.Pix[i+1] != b.Pix[i+1] || a.Pix[i+2] != b.Pix[i+2] {
				diff++
			}
		}
		return diff
	}

	// Single-chapter reel omits chapter counter (identical to RenderIntroCardWithTheme).
	single, err := RenderIntroCardWithOptions(800, 500, "admin", "WF-01", "Create Project", "Story text.", IntroCardOptions{
		ChapterIndex: 1,
		ChapterTotal: 1,
	})
	if err != nil {
		t.Fatalf("RenderIntroCardWithOptions single: %v", err)
	}
	base, err := RenderIntroCardWithTheme(800, 500, "admin", "WF-01", "Create Project", "Story text.", Theme{})
	if err != nil {
		t.Fatalf("RenderIntroCardWithTheme: %v", err)
	}
	if d := countDiff(single, base); d != 0 {
		t.Fatalf("expected ChapterTotal=1 to match RenderIntroCardWithTheme, diff=%d", d)
	}

	// Multi-chapter intro card draws crisp chapter counter across dark/light themes & compact/wide sizes.
	for _, tc := range []struct {
		name  string
		w, h  int
		theme Theme
	}{
		{"desktop_slate", 1280, 800, Theme{Preset: ThemePresetSlate}},
		{"desktop_light_nofooter", 1280, 800, Theme{Preset: ThemePresetLight, HideFooter: true}},
		{"mobile_emerald", 390, 844, Theme{Preset: ThemePresetEmerald}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutCounter, err := RenderIntroCardWithTheme(tc.w, tc.h, "admin", "WF-02", "Manage Projects", "As an admin, I want to manage projects.", tc.theme)
			if err != nil {
				t.Fatal(err)
			}
			withCounter, err := RenderIntroCardWithOptions(tc.w, tc.h, "admin", "WF-02", "Manage Projects", "As an admin, I want to manage projects.", IntroCardOptions{
				Theme:        tc.theme,
				ChapterIndex: 2,
				ChapterTotal: 6,
			})
			if err != nil {
				t.Fatal(err)
			}
			if d := countDiff(withoutCounter, withCounter); d < 40 {
				t.Fatalf("%s: expected multi-chapter counter to draw >40 pixels, diff=%d", tc.name, d)
			}
		})
	}
}

func TestMinimalBaseTitlePillAndCleanSuppressionWithFFmpeg(t *testing.T) {
	if got := minimalBaseCaption("WF-01 · Manage Projects", "WF-01"); got != "Manage Projects" {
		t.Fatalf("minimalBaseCaption = %q, want %q", got, "Manage Projects")
	}
	if got := minimalBaseCaption("Create Project", "WF-01"); got != "Create Project" {
		t.Fatalf("minimalBaseCaption = %q, want %q", got, "Create Project")
	}

	ffmpegPath, ffprobePath, err := FindFFmpeg()
	if err != nil {
		t.Skipf("skipping ffmpeg minimal pill test: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	makeClips := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		writeOne := func(base, wfID, title string, steps []StepCaption) {
			vp := filepath.Join(dir, base+".mp4")
			if err := runFFmpeg(ctx, ffmpegPath,
				"-y", "-f", "lavfi", "-i", "color=c=#f8fafc:s=640x400:d=1.2:r=15",
				"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", vp,
			); err != nil {
				t.Fatalf("create synthetic clip %s: %v", base, err)
			}
			meta := ClipMeta{
				Role:       "admin",
				WorkflowID: wfID,
				Title:      title,
				Story:      "As an admin, I want self-explanatory videos.",
				Viewport:   "desktop",
				Width:      640,
				Height:     400,
				FPS:        15,
				VideoFile:  base + ".mp4",
				DurationMS: 1200,
				Steps:      steps,
				RecordedAt: time.Now().UTC(),
			}
			b, _ := json.Marshal(meta)
			if err := os.WriteFile(filepath.Join(dir, base+".meta.json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// Chapter 1: ZERO steps (must display clean chapter title pill throughout).
		writeOne("admin__wf01__1", "WF-01", "Browse Orders", nil)
		// Chapter 2: Late first step at 700ms (must display chapter title pill before 700ms).
		writeOne("admin__wf02__2", "WF-02", "Approve Refund", []StepCaption{
			{OffsetMS: 700, Caption: "Click approve button"},
		})
		return dir
	}

	// 1. Minimal showcase reel with default 1.8s intro cards and base chapter-title pill.
	minOut := t.TempDir()
	minManifest, err := Compose(ctx, ComposeOptions{
		ClipsDir:    makeClips(t),
		OutDir:      minOut,
		FFmpegPath:  ffmpegPath,
		FFprobePath: ffprobePath,
		Profile:     "showcase",
		Overlay:     "minimal",
		FPS:         15,
	})
	if err != nil {
		t.Fatalf("Compose minimal: %v", err)
	}
	if len(minManifest.Reels) != 1 || len(minManifest.Reels[0].Chapters) != 2 {
		t.Fatalf("unexpected minimal manifest: %+v", minManifest)
	}
	for i, ch := range minManifest.Reels[0].Chapters {
		if ch.IntroMS < 1500 {
			t.Errorf("chapter %d IntroMS = %d, want ~1800ms default intro card", i, ch.IntroMS)
		}
	}

	// Extract a frame during chapter 1 clip body (after its intro card) and confirm
	// the bottom-center pill is drawn on the light background (non-uniform pixels at bottom center).
	ch0 := minManifest.Reels[0].Chapters[0]
	sampleSec := float64(ch0.IntroMS+500) / 1000.0
	minFramePath := filepath.Join(t.TempDir(), "min_ch0.png")
	if err := extractPoster(ctx, ffmpegPath, filepath.Join(minOut, minManifest.Reels[0].VideoPath), minFramePath, sampleSec); err != nil {
		t.Fatalf("extract minimal ch0 frame: %v", err)
	}
	minBytes, err := os.ReadFile(minFramePath)
	if err != nil {
		t.Fatal(err)
	}
	minDecoded, err := png.Decode(bytes.NewReader(minBytes))
	if err != nil {
		t.Fatal(err)
	}
	// Bottom-center pill sits near (320, 360) on a 640x400 solid #f8fafc clip -> must be dark pill, not #f8fafc!
	r, g, b, _ := minDecoded.At(320, 360).RGBA()
	if (r>>8) > 120 && (g>>8) > 120 && (b>>8) > 120 {
		t.Fatalf("expected visible minimal chapter-title pill at bottom center (320,360), got light bg RGB=(%d,%d,%d)", r>>8, g>>8, b>>8)
	}

	// 2. Clean reel of the same clips must have 0 intro cards and NO bottom-center pill.
	cleanOut := t.TempDir()
	cleanManifest, err := Compose(ctx, ComposeOptions{
		ClipsDir:    makeClips(t),
		OutDir:      cleanOut,
		FFmpegPath:  ffmpegPath,
		FFprobePath: ffprobePath,
		Profile:     "showcase",
		Overlay:     "clean",
		FPS:         15,
	})
	if err != nil {
		t.Fatalf("Compose clean: %v", err)
	}
	for i, ch := range cleanManifest.Reels[0].Chapters {
		if ch.IntroMS != 0 {
			t.Errorf("clean chapter %d IntroMS = %d, want 0", i, ch.IntroMS)
		}
	}
	cleanFramePath := filepath.Join(t.TempDir(), "clean_ch0.png")
	if err := extractPoster(ctx, ffmpegPath, filepath.Join(cleanOut, cleanManifest.Reels[0].VideoPath), cleanFramePath, 0.5); err != nil {
		t.Fatalf("extract clean ch0 frame: %v", err)
	}
	cleanBytes, err := os.ReadFile(cleanFramePath)
	if err != nil {
		t.Fatal(err)
	}
	cleanDecoded, err := png.Decode(bytes.NewReader(cleanBytes))
	if err != nil {
		t.Fatal(err)
	}
	cr, cg, cb, _ := cleanDecoded.At(320, 360).RGBA()
	if (cr>>8) < 200 || (cg>>8) < 200 || (cb>>8) < 200 {
		t.Fatalf("expected clean overlay to leave bottom center unobstructed (#f8fafc), got RGB=(%d,%d,%d)", cr>>8, cg>>8, cb>>8)
	}
}
