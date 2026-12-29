package video

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/math/fixed"
)

// IntroCardOptions configures optional metadata rendered on a chapter intro card.
type IntroCardOptions struct {
	Theme        Theme
	ChapterIndex int
	ChapterTotal int
}

// RenderIntroCard renders a clean dark-slate intro title card PNG image for a
// workflow chapter with an accent bar, role badge, workflow ID + feature title,
// and word-wrapped requirement story using proportional TrueType typography.
func RenderIntroCard(width, height int, role, workflowID, title, story string) (*image.RGBA, error) {
	return RenderIntroCardWithOptions(width, height, role, workflowID, title, story, IntroCardOptions{})
}

// RenderIntroCardWithTheme renders a themed intro title card PNG image for a
// workflow chapter using proportional TrueType/OpenType typography.
func RenderIntroCardWithTheme(width, height int, role, workflowID, title, story string, theme Theme) (*image.RGBA, error) {
	return RenderIntroCardWithOptions(width, height, role, workflowID, title, story, IntroCardOptions{Theme: theme})
}

// RenderIntroCardWithOptions renders a themed intro title card PNG image for a
// workflow chapter using proportional TrueType/OpenType typography, including
// an optional multi-chapter progress label (for example "Chapter 2 of 6") when
// opts.ChapterTotal > 1.
func RenderIntroCardWithOptions(width, height int, role, workflowID, title, story string, opts IntroCardOptions) (*image.RGBA, error) {
	theme := opts.Theme
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video: invalid intro card dimensions %dx%d", width, height)
	}
	if err := ValidateTheme(theme); err != nil {
		return nil, err
	}

	rt := ResolveTheme(theme, role)
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	// Rich vertical gradient backdrop with subtle top-left accent glow.
	topR, topG, topB := float64(rt.BackdropStart.R), float64(rt.BackdropStart.G), float64(rt.BackdropStart.B)
	botR, botG, botB := float64(rt.BackdropEnd.R), float64(rt.BackdropEnd.G), float64(rt.BackdropEnd.B)
	glowCX := float64(width) * 0.22
	glowCY := float64(height) * 0.16
	glowRad := float64(max(width, height)) * 0.65
	glowStrength := 0.14
	if !rt.Dark {
		glowStrength = 0.08
	}
	for y := 0; y < height; y++ {
		ty := float64(y) / float64(max(height-1, 1))
		baseR := topR + (botR-topR)*ty
		baseG := topG + (botG-topG)*ty
		baseB := topB + (botB-topB)*ty
		dy := float64(y) - glowCY
		for x := 0; x < width; x++ {
			dx := float64(x) - glowCX
			dist := math.Hypot(dx, dy)
			glow := 0.0
			if dist < glowRad {
				g := 1 - dist/glowRad
				glow = g * g * glowStrength
			}
			r := clampByte(baseR*(1-glow) + float64(rt.Accent.R)*glow)
			g := clampByte(baseG*(1-glow) + float64(rt.Accent.G)*glow)
			b := clampByte(baseB*(1-glow) + float64(rt.Accent.B)*glow)
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}

	// Top horizontal accent gradient bar.
	barH := max(6, height/96)
	for y := 0; y < barH && y < height; y++ {
		for x := 0; x < width; x++ {
			t := float64(x) / float64(max(width-1, 1))
			c := lerpRGBA(rt.Accent, rt.AccentSecondary, t)
			img.SetRGBA(x, y, c)
		}
	}

	padX := max(24, width/14)
	contentW := max(120, width-2*padX)
	compact := width < 640

	// Responsive typographic scale.
	var (
		pillFontSize   = 14.5
		titleFontSize  = 40.0
		storyFontSize  = 21.0
		footerFontSize = 13.5
		pillH          = 34
		pillPadX       = 16
		titleLineGap   = 12
		storyLineGap   = 10
		sectionGap     = 26
	)
	if compact {
		pillFontSize = 12.0
		titleFontSize = 23.0
		storyFontSize = 14.5
		footerFontSize = 11.5
		pillH = 28
		pillPadX = 12
		titleLineGap = 7
		storyLineGap = 7
		sectionGap = 18
	} else if width < 960 {
		pillFontSize = 13.5
		titleFontSize = 31.0
		storyFontSize = 18.0
		footerFontSize = 12.5
		pillH = 31
		pillPadX = 14
		titleLineGap = 9
		storyLineGap = 8
		sectionGap = 22
	}

	pillFace := mustGetFace(rt.FontPath, fontRoleMedium, pillFontSize)
	titleFace := mustGetFace(rt.FontPath, fontRoleBold, titleFontSize)
	storyFace := mustGetFace(rt.FontPath, fontRoleRegular, storyFontSize)
	footerFace := mustGetFace(rt.FontPath, fontRoleMedium, footerFontSize)

	// Build heading text.
	heading := strings.TrimSpace(title)
	if id := strings.TrimSpace(workflowID); id != "" {
		if heading != "" {
			heading = id + " \u00b7 " + heading
		} else {
			heading = id
		}
	}
	if heading == "" {
		heading = "Workflow Verification"
	}

	roleLabel := strings.ToUpper(strings.TrimSpace(role))
	if roleLabel == "" {
		roleLabel = "PUBLIC"
	}

	titleLines := titleFace.wrap(heading, contentW)
	if len(titleLines) > 3 {
		titleLines = append(titleLines[:2], titleFace.truncate(titleLines[2], contentW))
	}
	storyLines := storyFace.wrap(strings.TrimSpace(story), contentW)
	maxStoryLines := 5
	if compact {
		maxStoryLines = 6
	}
	if len(storyLines) > maxStoryLines {
		storyLines = append(storyLines[:maxStoryLines-1], storyFace.truncate(storyLines[maxStoryLines-1], contentW))
	}

	titleMetrics := titleFace.metrics()
	storyMetrics := storyFace.metrics()
	titleLineH := titleMetrics.Height.Ceil() + titleLineGap
	storyLineH := storyMetrics.Height.Ceil() + storyLineGap

	// Compute total vertical content block height to center visually.
	blockH := pillH + sectionGap + len(titleLines)*titleLineH
	if len(storyLines) > 0 {
		blockH += 28 + len(storyLines)*storyLineH
	}
	footerReserve := 0
	if !rt.HideFooter {
		footerReserve = 42
	}
	curY := max(barH+28, (height-footerReserve-blockH)/2)

	// Role pill badge with soft drop shadow and optional right-aligned chapter progress.
	pillTextW := pillFace.measurePx(roleLabel)
	pillW := pillTextW + pillPadX*2
	pillShadowAlpha := clampByte(70 * rt.ShadowAlphaScale)
	drawSoftShadowColored(img, padX, curY, pillW, pillH, pillH/2, 8, 3, pillShadowAlpha, rt.ShadowColor)
	drawRoundedRect(img, padX, curY, pillW, pillH, pillH/2, rt.RolePillBg)
	drawRoundedRectOutline(img, padX, curY, pillW, pillH, pillH/2, rt.Accent)
	pillFace.drawCenteredXY(img, padX, curY, pillW, pillH, roleLabel, rt.RolePillText)

	chapterLabel := ""
	if opts.ChapterTotal > 1 && opts.ChapterIndex >= 1 && opts.ChapterIndex <= opts.ChapterTotal {
		chapterLabel = fmt.Sprintf("Chapter %d of %d", opts.ChapterIndex, opts.ChapterTotal)
	}
	chapterDrawn := false
	if chapterLabel != "" {
		chapW := footerFace.measurePx(chapterLabel)
		chapX := padX + contentW - chapW
		if chapX >= padX+pillW+16 {
			footerFace.drawCenteredInBox(img, chapX, curY, pillH, chapterLabel, rt.TextMuted)
			chapterDrawn = true
		}
	}
	curY += pillH + sectionGap

	// Heading lines with subtle drop shadow on dark themes.
	titleShadow := color.RGBA{R: rt.ShadowColor.R, G: rt.ShadowColor.G, B: rt.ShadowColor.B, A: 130}
	for _, line := range titleLines {
		baseline := fixed.I(curY) + titleMetrics.Ascent
		if rt.Dark {
			titleFace.drawBaseline(img, padX+1, baseline+fixed.I(2), line, titleShadow)
		}
		titleFace.drawBaseline(img, padX, baseline, line, rt.TextPrimary)
		curY += titleLineH
	}

	// Accent divider + story text.
	if len(storyLines) > 0 {
		curY += 6
		divW := min(contentW, max(96, width/5))
		drawRoundedRect(img, padX, curY, divW, 3, 2, rt.Accent)
		curY += 22
		for _, line := range storyLines {
			baseline := fixed.I(curY) + storyMetrics.Ascent
			storyFace.drawBaseline(img, padX, baseline, line, rt.TextSecondary)
			curY += storyLineH
		}
	}

	// Optional bottom brand metadata bar.
	if !rt.HideFooter {
		footerMetrics := footerFace.metrics()
		footerH := footerMetrics.Height.Ceil()
		footerY := height - max(26, footerH+16)
		drawRect(img, padX, footerY-12, contentW, 1, rt.FooterRule)
		brandW := footerFace.measurePx(rt.BrandName)
		footerFace.drawCenteredInBox(img, padX, footerY, footerH, rt.BrandName, rt.TextMuted)
		if chapterLabel != "" && !chapterDrawn {
			chapW := footerFace.measurePx(chapterLabel)
			chapX := padX + contentW - chapW
			if chapX >= padX+brandW+16 {
				footerFace.drawCenteredInBox(img, chapX, footerY, footerH, chapterLabel, rt.TextMuted)
			}
		}
	}

	return img, nil
}

// RenderOverlayBar renders a full-frame transparent RGBA image with a crisp
// semi-transparent lower-third feature bar displaying the role pill, workflow
// ID, feature title, and optional active step caption.
func RenderOverlayBar(width, height int, role, workflowID, title, stepCaption string) (*image.RGBA, error) {
	return RenderOverlayBarWithTheme(width, height, role, workflowID, title, stepCaption, Theme{})
}

// RenderOverlayBarWithTheme renders a themed full-frame transparent RGBA image
// with a lower-third feature bar using proportional TrueType/OpenType typography.
func RenderOverlayBarWithTheme(width, height int, role, workflowID, title, stepCaption string, theme Theme) (*image.RGBA, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video: invalid overlay dimensions %dx%d", width, height)
	}
	if err := ValidateTheme(theme); err != nil {
		return nil, err
	}

	rt := ResolveTheme(theme, role)
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	compact := width < 640
	hasStep := strings.TrimSpace(stepCaption) != ""

	barH := 54
	if compact {
		barH = 42
		if hasStep {
			barH = 66
		}
	}
	if barH > height/3 {
		barH = max(24, height/3)
	}
	barY := height - barH

	// Soft top shadow feather above the lower-third bar.
	maxShadow := 48.0 * rt.ShadowAlphaScale
	for sy := 0; sy < 8 && barY-1-sy >= 0; sy++ {
		a := uint8(math.Round(float64(8-sy) / 8.0 * maxShadow))
		drawRect(img, 0, barY-1-sy, width, 1, color.RGBA{R: rt.ShadowColor.R, G: rt.ShadowColor.G, B: rt.ShadowColor.B, A: a})
	}

	// Translucent backdrop + crisp 2px top accent rule.
	drawRect(img, 0, barY, width, barH, rt.BarBg)
	drawRect(img, 0, barY, width, 2, rt.Accent)

	padX := 18
	pillFontSize := 12.0
	titleFontSize := 15.0
	stepFontSize := 13.5
	pillPadX := 11
	pillH := 28
	if compact {
		padX = 10
		pillFontSize = 10.0
		titleFontSize = 12.5
		stepFontSize = 12.0
		pillPadX = 8
		pillH = 22
	}

	pillFace := mustGetFace(rt.FontPath, fontRoleMedium, pillFontSize)
	titleFace := mustGetFace(rt.FontPath, fontRoleMedium, titleFontSize)
	stepFace := mustGetFace(rt.FontPath, fontRoleMedium, stepFontSize)

	roleLabel := strings.ToUpper(strings.TrimSpace(role))
	if roleLabel == "" {
		roleLabel = "PUBLIC"
	}

	pillW := pillFace.measurePx(roleLabel) + pillPadX*2
	pillY := barY + (barH-pillH)/2
	if compact && hasStep {
		pillY = barY + 8
	}

	drawRoundedRect(img, padX, pillY, pillW, pillH, pillH/2, rt.RolePillBg)
	drawRoundedRectOutline(img, padX, pillY, pillW, pillH, pillH/2, rt.Accent)
	pillFace.drawCenteredXY(img, padX, pillY, pillW, pillH, roleLabel, rt.RolePillText)

	featureText := strings.TrimSpace(title)
	if id := strings.TrimSpace(workflowID); id != "" {
		if featureText != "" {
			featureText = id + " \u00b7 " + featureText
		} else {
			featureText = id
		}
	}
	if featureText == "" {
		featureText = "Workflow"
	}

	textX := padX + pillW + 14
	rowBoxY := barY
	rowBoxH := barH
	if compact && hasStep {
		textX = padX + pillW + 10
		rowBoxY = pillY
		rowBoxH = pillH
	}

	stepText := strings.TrimSpace(stepCaption)
	if !hasStep {
		avail := max(40, width-textX-padX)
		featureText = titleFace.truncate(featureText, avail)
		titleFace.drawCenteredInBox(img, textX, rowBoxY, rowBoxH, featureText, rt.TextPrimary)
		return img, nil
	}

	if compact {
		availTop := max(40, width-textX-padX)
		featureText = titleFace.truncate(featureText, availTop)
		titleFace.drawCenteredInBox(img, textX, rowBoxY, rowBoxH, featureText, rt.TextPrimary)

		stepLabel := "\u2192 " + stepText
		stepLabel = stepFace.truncate(stepLabel, max(40, width-2*padX))
		stepBoxY := pillY + pillH + 4
		stepBoxH := max(16, barY+barH-stepBoxY-4)
		stepFace.drawCenteredInBox(img, padX, stepBoxY, stepBoxH, stepLabel, rt.StepPillText)
		return img, nil
	}

	// Wide layout: feature title on left, step caption pill on right.
	remW := max(160, width-textX-padX)
	featureNeed := titleFace.measurePx(featureText) + 20
	minFeatureW := min(featureNeed, remW*48/100)
	maxStepW := max(120, remW-minFeatureW)
	stepDisplay := stepFace.truncate(stepText, max(40, maxStepW-28))
	stepPillW := stepFace.measurePx(stepDisplay) + 28
	stepPillH := 30
	stepPillX := width - padX - stepPillW
	stepPillY := barY + (barH-stepPillH)/2

	availFeature := max(40, stepPillX-textX-16)
	featureText = titleFace.truncate(featureText, availFeature)
	titleFace.drawCenteredInBox(img, textX, barY, barH, featureText, rt.TextPrimary)

	drawRoundedRect(img, stepPillX, stepPillY, stepPillW, stepPillH, 8, rt.StepPillBg)
	drawRoundedRectOutline(img, stepPillX, stepPillY, stepPillW, stepPillH, 8, rt.StepPillBorder)
	stepFace.drawCenteredXY(img, stepPillX, stepPillY, stepPillW, stepPillH, stepDisplay, rt.StepPillText)

	return img, nil
}

// RenderMinimalStepOverlay renders a sleek floating bottom-center translucent
// step pill with a role accent dot and soft shadow, leaving the rest of the
// viewport completely unobstructed.
func RenderMinimalStepOverlay(width, height int, role, stepCaption string) (*image.RGBA, error) {
	return RenderMinimalStepOverlayWithTheme(width, height, role, stepCaption, Theme{})
}

// RenderMinimalStepOverlayWithTheme renders a themed floating bottom-center
// translucent step pill with proportional TrueType/OpenType typography.
func RenderMinimalStepOverlayWithTheme(width, height int, role, stepCaption string, theme Theme) (*image.RGBA, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video: invalid minimal overlay dimensions %dx%d", width, height)
	}
	if err := ValidateTheme(theme); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	caption := strings.TrimSpace(stepCaption)
	if caption == "" {
		return img, nil
	}

	rt := ResolveTheme(theme, role)
	compact := width < 640
	phoneCanvas := isPhoneFrameStyle(rt.FrameStyle)
	fontSize := 14.5
	padX := 18
	pillH := 38
	dotR := 4.5
	dotGap := 11
	bottomMargin := 22
	if phoneCanvas {
		fontSize = 13.0
		padX = 16
		pillH = 34
		dotR = 4.0
		dotGap = 9
		bottomMargin = 24
	} else if compact {
		fontSize = 12.0
		padX = 13
		pillH = 30
		dotR = 3.5
		dotGap = 8
		bottomMargin = 14
	}

	face := mustGetFace(rt.FontPath, fontRoleMedium, fontSize)
	maxPillW := max(80, width*82/100)
	if phoneCanvas {
		maxPillW = max(120, width-36)
	}
	maxTextW := max(40, maxPillW-padX*2-int(math.Ceil(dotR*2))-dotGap)
	display := face.truncate(caption, maxTextW)
	textW := face.measurePx(display)

	pillW := padX*2 + int(math.Ceil(dotR*2)) + dotGap + textW
	if pillW > width-16 {
		pillW = max(24, width-16)
	}
	if pillH > height-16 {
		pillH = max(16, height-16)
	}

	pillX := (width - pillW) / 2
	pillY := max(8, height-pillH-bottomMargin)
	rad := pillH / 2

	// Soft floating elevation shadow behind pill.
	shadowAlpha := clampByte(110 * rt.ShadowAlphaScale)
	drawSoftShadowColored(img, pillX, pillY, pillW, pillH, rad, 14, 4, shadowAlpha, rt.ShadowColor)
	if !rt.Dark {
		drawSoftShadowColored(img, pillX, pillY, pillW, pillH, rad, 4, 1, 22, rt.ShadowColor)
	}

	// Frosted pill body + crisp specular hairline border.
	drawRoundedRect(img, pillX, pillY, pillW, pillH, rad, rt.MinimalPillBg)
	drawRoundedRectOutline(img, pillX, pillY, pillW, pillH, rad, rt.MinimalPillEdge)

	// Accent status dot with soft outer glow.
	dotCX := float64(pillX+padX) + dotR
	dotCY := float64(pillY) + float64(pillH)*0.5
	drawCircleAA(img, dotCX, dotCY, dotR+2.5, color.RGBA{R: rt.Accent.R, G: rt.Accent.G, B: rt.Accent.B, A: 72})
	drawCircleAA(img, dotCX, dotCY, dotR, rt.Accent)

	// Optically centered proportional caption text.
	textX := pillX + padX + int(math.Ceil(dotR*2)) + dotGap
	face.drawCenteredInBox(img, textX, pillY, pillH, display, rt.MinimalPillText)

	return img, nil
}

type phoneFrameSpec struct {
	style       string
	bezelX      int
	bezelTop    int
	bezelBottom int
	rimWidth    int
	statusBarH  int
	homeBarH    int
	screenRad   int
	bezelRad    int
	outerRad    int
	padX        int
	padTop      int
	padBottom   int
}

func getPhoneFrameSpec(style string) phoneFrameSpec {
	if style == FrameStylePixel {
		return phoneFrameSpec{
			style:       FrameStylePixel,
			bezelX:      11,
			bezelTop:    11,
			bezelBottom: 11,
			rimWidth:    3,
			statusBarH:  36,
			homeBarH:    22,
			screenRad:   30,
			bezelRad:    39,
			outerRad:    41,
			padX:        76,
			padTop:      56,
			padBottom:   84,
		}
	}
	return phoneFrameSpec{
		style:       FrameStyleIPhone,
		bezelX:      11,
		bezelTop:    11,
		bezelBottom: 11,
		rimWidth:    3,
		statusBarH:  44,
		homeBarH:    22,
		screenRad:   40,
		bezelRad:    51,
		outerRad:    54,
		padX:        76,
		padTop:      56,
		padBottom:   84,
	}
}

type phoneFrameGeo struct {
	spec    phoneFrameSpec
	screenX int
	screenY int
	screenW int
	screenH int
	bezelX  int
	bezelY  int
	bezelW  int
	bezelH  int
	outerX  int
	outerY  int
	outerW  int
	outerH  int
}

func computePhoneFrameGeo(vpX, vpY, vpW, vpH int, style string) phoneFrameGeo {
	spec := getPhoneFrameSpec(style)
	screenX := vpX
	screenY := vpY - spec.statusBarH
	screenW := vpW
	screenH := spec.statusBarH + vpH + spec.homeBarH
	bezelX := screenX - spec.bezelX
	bezelY := screenY - spec.bezelTop
	bezelW := screenW + 2*spec.bezelX
	bezelH := screenH + spec.bezelTop + spec.bezelBottom
	outerX := bezelX - spec.rimWidth
	outerY := bezelY - spec.rimWidth
	outerW := bezelW + 2*spec.rimWidth
	outerH := bezelH + 2*spec.rimWidth
	return phoneFrameGeo{
		spec:    spec,
		screenX: screenX,
		screenY: screenY,
		screenW: screenW,
		screenH: screenH,
		bezelX:  bezelX,
		bezelY:  bezelY,
		bezelW:  bezelW,
		bezelH:  bezelH,
		outerX:  outerX,
		outerY:  outerY,
		outerW:  outerW,
		outerH:  outerH,
	}
}

// BrowserFrameLayout computes a balanced showcase canvas and inner viewport
// placement preserving the aspect ratio of targetW x targetH with even sizes.
func BrowserFrameLayout(targetW, targetH int) (canvasW, canvasH, vpX, vpY, vpW, vpH int) {
	return BrowserFrameLayoutWithTheme(targetW, targetH, Theme{})
}

// BrowserFrameLayoutWithTheme computes showcase canvas and inner viewport
// placement honoring theme.FrameStyle (including full 1:1 native-resolution
// iPhone and Google Pixel device canvases and zero-title-bar minimal frames).
func BrowserFrameLayoutWithTheme(targetW, targetH int, theme Theme) (canvasW, canvasH, vpX, vpY, vpW, vpH int) {
	frameStyle := ResolveFrameStyle(theme.FrameStyle, "", targetW, targetH)
	if isPhoneFrameStyle(frameStyle) {
		spec := getPhoneFrameSpec(frameStyle)
		vpW = makeEven(max(targetW, 240))
		vpH = makeEven(max(targetH, 320))
		screenW := vpW
		screenH := spec.statusBarH + vpH + spec.homeBarH
		outerW := screenW + 2*(spec.bezelX+spec.rimWidth)
		outerH := screenH + spec.bezelTop + spec.bezelBottom + 2*spec.rimWidth
		canvasW = makeEven(outerW + 2*spec.padX)
		canvasH = makeEven(outerH + spec.padTop + spec.padBottom)
		outerX := (canvasW - outerW) / 2
		outerY := spec.padTop
		vpX = outerX + spec.rimWidth + spec.bezelX
		vpY = outerY + spec.rimWidth + spec.bezelTop + spec.statusBarH
		return canvasW, canvasH, vpX, vpY, vpW, vpH
	}

	canvasW = makeEven(max(targetW, 320))
	canvasH = makeEven(max(targetH, 240))

	padX := max(20, canvasW/26)
	padY := max(18, canvasH/24)
	titleBarH := 36
	if canvasW < 520 {
		titleBarH = 28
		padX = 14
		padY = 14
	}
	if frameStyle == FrameStyleMinimal {
		titleBarH = 0
		padX = max(24, canvasW/24)
		padY = max(22, canvasH/22)
		if canvasW < 520 {
			padX = 16
			padY = 16
		}
	}

	availW := max(64, canvasW-2*padX)
	availH := max(64, canvasH-2*padY-titleBarH)

	scaleW := float64(availW) / float64(canvasW)
	scaleH := float64(availH) / float64(canvasH)
	s := math.Min(scaleW, scaleH)

	vpW = makeEven(max(64, int(math.Floor(float64(canvasW)*s))))
	vpH = makeEven(max(64, int(math.Floor(float64(canvasH)*s))))
	if vpW > availW {
		vpW = makeEven(availW - (availW % 2))
	}
	if vpH > availH {
		vpH = makeEven(availH - (availH % 2))
	}

	totalWinH := titleBarH + vpH
	winY := max(padY/2, (canvasH-totalWinH)/2)
	vpX = (canvasW - vpW) / 2
	vpY = winY + titleBarH
	if vpY+vpH > canvasH {
		vpY = max(titleBarH, canvasH-vpH)
	}
	return canvasW, canvasH, vpX, vpY, vpW, vpH
}

func frameWindowChromeDims(canvasW, vpY int, frameStyle string) (titleBarH, winRad int) {
	if frameStyle == FrameStyleMinimal {
		winRad = 14
		if canvasW < 520 {
			winRad = 11
		}
		return 0, winRad
	}
	titleBarH = min(36, vpY)
	winRad = 12
	if canvasW < 520 {
		titleBarH = min(28, vpY)
		winRad = 10
	}
	return titleBarH, winRad
}

// RenderBrowserFrame renders a showcase browser window backdrop: a dark
// slate-indigo gradient canvas with soft drop shadow behind a rounded window
// chrome and macOS-style 36px title bar directly above the (vpX, vpY, vpW, vpH)
// viewport region.
func RenderBrowserFrame(canvasW, canvasH, vpX, vpY, vpW, vpH int, role, title string) (*image.RGBA, error) {
	return RenderBrowserFrameWithTheme(canvasW, canvasH, vpX, vpY, vpW, vpH, role, title, Theme{})
}

// RenderBrowserFrameWithTheme renders a themed showcase window backdrop
// supporting macOS, minimal (zero title bar), and neutral browser frame styles.
func RenderBrowserFrameWithTheme(canvasW, canvasH, vpX, vpY, vpW, vpH int, role, title string, theme Theme) (*image.RGBA, error) {
	if canvasW <= 0 || canvasH <= 0 || vpW <= 0 || vpH <= 0 {
		return nil, fmt.Errorf("video: invalid browser frame dimensions canvas=%dx%d vp=%dx%d", canvasW, canvasH, vpW, vpH)
	}
	if vpX < 0 || vpY < 0 || vpX+vpW > canvasW || vpY+vpH > canvasH {
		return nil, fmt.Errorf("video: viewport (%d,%d %dx%d) exceeds canvas %dx%d", vpX, vpY, vpW, vpH, canvasW, canvasH)
	}
	if err := ValidateTheme(theme); err != nil {
		return nil, err
	}

	rt := ResolveTheme(theme, role)
	rt.FrameStyle = ResolveFrameStyle(rt.FrameStyle, "", vpW, vpH)
	img := image.NewRGBA(image.Rect(0, 0, canvasW, canvasH))

	// Diagonal showcase gradient backdrop with gentle top-center accent glow.
	glowCX := float64(canvasW) * 0.5
	glowCY := float64(canvasH) * 0.08
	glowRad := float64(max(canvasW, canvasH)) * 0.72
	glowStrength := 0.14
	if !rt.Dark {
		glowStrength = 0.07
	}
	for y := 0; y < canvasH; y++ {
		ty := float64(y) / float64(max(canvasH-1, 1))
		dy := float64(y) - glowCY
		for x := 0; x < canvasW; x++ {
			tx := float64(x) / float64(max(canvasW-1, 1))
			t := tx*0.45 + ty*0.55
			base := lerpRGBA(rt.BackdropStart, rt.BackdropEnd, t)
			dist := math.Hypot(float64(x)-glowCX, dy)
			if dist < glowRad {
				g := 1 - dist/glowRad
				glow := g * g * glowStrength
				base = color.RGBA{
					R: clampByte(float64(base.R)*(1-glow) + float64(rt.Accent.R)*glow),
					G: clampByte(float64(base.G)*(1-glow) + float64(rt.Accent.G)*glow),
					B: clampByte(float64(base.B)*(1-glow) + float64(rt.Accent.B)*glow),
					A: 255,
				}
			}
			img.SetRGBA(x, y, base)
		}
	}

	if isPhoneFrameStyle(rt.FrameStyle) {
		renderPhoneFrameBackdrop(img, vpX, vpY, vpW, vpH, rt)
		return img, nil
	}

	titleBarH, winRad := frameWindowChromeDims(canvasW, vpY, rt.FrameStyle)
	winX := vpX
	winY := vpY - titleBarH
	winW := vpW
	winH := titleBarH + vpH

	// Layered soft elevation shadow behind window.
	shadowAlpha := clampByte(150 * rt.ShadowAlphaScale)
	drawSoftShadowColored(img, winX, winY, winW, winH, winRad, 24, 10, shadowAlpha, rt.ShadowColor)
	if !rt.Dark {
		drawSoftShadowColored(img, winX, winY, winW, winH, winRad, 7, 2, 26, rt.ShadowColor)
	}

	// Window base card + viewport placeholder fill.
	drawRoundedRect(img, winX, winY, winW, winH, winRad, rt.ChromeSurface)

	// Title bar chrome (omitted in FrameStyleMinimal where titleBarH == 0).
	if titleBarH >= 16 {
		drawTopRoundedRect(img, winX, winY, winW, titleBarH, winRad, rt.ChromeBg)
		drawRect(img, winX, vpY-1, winW, 1, rt.ChromeDivider)

		controlsSpace := 24
		if rt.FrameStyle == FrameStyleMacOS {
			dotY := float64(winY) + float64(titleBarH)*0.5
			dotR := 5.2
			dotStart := float64(winX) + 18.0
			dotStep := 18.0
			if titleBarH < 32 {
				dotR = 4.0
				dotStart = float64(winX) + 14.0
				dotStep = 14.0
			}
			drawCircleAA(img, dotStart, dotY, dotR, color.RGBA{R: 239, G: 68, B: 68, A: 255})
			drawCircleAA(img, dotStart+dotStep, dotY, dotR, color.RGBA{R: 245, G: 158, B: 11, A: 255})
			drawCircleAA(img, dotStart+dotStep*2, dotY, dotR, color.RGBA{R: 34, G: 197, B: 94, A: 255})
			controlsSpace = int(dotStep*3) + 28
		}

		// Centered clean URL / title pill.
		label := rt.BrandURL
		if label == "" {
			label = strings.TrimSpace(title)
		}
		if label == "" {
			label = strings.TrimSpace(role)
		}
		if label == "" {
			label = rt.BrandName
		}

		pillFontSize := 12.5
		if titleBarH < 32 || winW < 640 {
			pillFontSize = 10.5
		}
		pillFace := mustGetFace(rt.FontPath, fontRoleMedium, pillFontSize)

		maxBarPillW := max(80, min(winW-controlsSpace*2, winW*58/100))
		if maxBarPillW >= 64 {
			showLock := rt.FrameStyle == FrameStyleBrowser
			lockReserve := 0
			if showLock {
				lockReserve = 16
			}
			disp := pillFace.truncate(label, max(32, maxBarPillW-28-lockReserve))
			textW := pillFace.measurePx(disp)
			pillW := min(maxBarPillW, textW+28+lockReserve)
			pillH := min(titleBarH-8, 24)
			if titleBarH < 32 {
				pillH = min(titleBarH-6, 20)
			}
			pillX := winX + (winW-pillW)/2
			pillY := winY + (titleBarH-pillH)/2
			drawRoundedRect(img, pillX, pillY, pillW, pillH, pillH/2, rt.URLPillBg)
			drawRoundedRectOutline(img, pillX, pillY, pillW, pillH, pillH/2, rt.URLPillBorder)

			if showLock {
				contentW := lockReserve + textW
				startX := pillX + (pillW-contentW)/2
				lockCX := float64(startX) + 5.0
				lockCY := float64(pillY) + float64(pillH)*0.5
				drawLockIcon(img, lockCX, lockCY, rt.TextMuted)
				pillFace.drawCenteredInBox(img, startX+lockReserve, pillY, pillH, disp, rt.URLPillText)
			} else {
				pillFace.drawCenteredXY(img, pillX, pillY, pillW, pillH, disp, rt.URLPillText)
			}
		}
	}

	// Crisp outer window border.
	drawRoundedRectOutline(img, winX, winY, winW, winH, winRad, rt.ChromeBorder)

	return img, nil
}

// RenderBrowserFrameForeground renders a transparent foreground chrome mask
// designed to be overlaid directly on top of the video viewport after placing
// it inside the backdrop produced by RenderBrowserFrame.
func RenderBrowserFrameForeground(backdrop *image.RGBA, vpX, vpY, vpW, vpH int) (*image.RGBA, error) {
	return RenderBrowserFrameForegroundWithTheme(backdrop, vpX, vpY, vpW, vpH, Theme{})
}

// RenderBrowserFrameForegroundWithTheme renders a themed transparent foreground
// chrome mask that restores smooth anti-aliased rounded viewport corners (all
// four corners in FrameStyleMinimal, bottom corners in macos/browser styles)
// and draws a crisp 1px outer window hairline border.
func RenderBrowserFrameForegroundWithTheme(backdrop *image.RGBA, vpX, vpY, vpW, vpH int, theme Theme) (*image.RGBA, error) {
	if backdrop == nil {
		return nil, fmt.Errorf("video: nil browser frame backdrop")
	}
	b := backdrop.Bounds()
	canvasW, canvasH := b.Dx(), b.Dy()
	if canvasW <= 0 || canvasH <= 0 || vpW <= 0 || vpH <= 0 {
		return nil, fmt.Errorf("video: invalid browser frame foreground dimensions canvas=%dx%d vp=%dx%d", canvasW, canvasH, vpW, vpH)
	}
	if vpX < 0 || vpY < 0 || vpX+vpW > canvasW || vpY+vpH > canvasH {
		return nil, fmt.Errorf("video: viewport (%d,%d %dx%d) exceeds canvas %dx%d", vpX, vpY, vpW, vpH, canvasW, canvasH)
	}

	rt := ResolveTheme(theme, "")
	rt.FrameStyle = ResolveFrameStyle(rt.FrameStyle, "", vpW, vpH)
	fg := image.NewRGBA(image.Rect(0, 0, canvasW, canvasH))

	if isPhoneFrameStyle(rt.FrameStyle) {
		renderPhoneFrameForeground(fg, backdrop, vpX, vpY, vpW, vpH, rt.FrameStyle)
		return fg, nil
	}

	titleBarH, winRad := frameWindowChromeDims(canvasW, vpY, rt.FrameStyle)
	winX := vpX
	winY := vpY - titleBarH
	winW := vpW
	winH := titleBarH + vpH

	cx := float64(winX) + float64(winW)*0.5
	cy := float64(winY) + float64(winH)*0.5
	halfW := float64(winW) * 0.5
	halfH := float64(winH) * 0.5
	rf := float64(winRad)

	leftMaxX := min(vpX+vpW, vpX+winRad+2)
	rightMinX := max(vpX, vpX+vpW-winRad-2)

	maskCornerRect := func(x0, x1, y0, y1 int) {
		for py := y0; py < y1; py++ {
			dy := float64(py) + 0.5 - cy
			for px := x0; px < x1; px++ {
				dx := float64(px) + 0.5 - cx
				d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
				if d <= -0.5 {
					continue
				}
				cov := 1.0
				if d < 0.5 {
					cov = d + 0.5
				}
				bg := backdrop.RGBAAt(px, py)
				a := uint8(math.Round(cov * float64(bg.A)))
				if a > 0 {
					pr := uint8(math.Round(cov * float64(bg.R)))
					pg := uint8(math.Round(cov * float64(bg.G)))
					pb := uint8(math.Round(cov * float64(bg.B)))
					if pr > a {
						pr = a
					}
					if pg > a {
						pg = a
					}
					if pb > a {
						pb = a
					}
					fg.SetRGBA(px, py, color.RGBA{R: pr, G: pg, B: pb, A: a})
				}
			}
		}
	}

	// Bottom corners are always masked.
	botMinY := max(vpY, vpY+vpH-winRad-2)
	botMaxY := min(canvasH, vpY+vpH)
	maskCornerRect(vpX, leftMaxX, botMinY, botMaxY)
	maskCornerRect(rightMinX, vpX+vpW, botMinY, botMaxY)

	// In minimal mode (no top title bar), mask top corners as well so all four
	// corners of the viewport have smooth anti-aliased rounding.
	if titleBarH == 0 {
		topMinY := max(0, vpY)
		topMaxY := min(vpY+vpH, vpY+winRad+2)
		maskCornerRect(vpX, leftMaxX, topMinY, topMaxY)
		maskCornerRect(rightMinX, vpX+vpW, topMinY, topMaxY)
	}

	// Draw uniform 1px outer window hairline border on top of viewport edges.
	drawRoundedRectOutline(fg, winX, winY, winW, winH, winRad, rt.ChromeBorder)

	return fg, nil
}

func renderPhoneFrameBackdrop(img *image.RGBA, vpX, vpY, vpW, vpH int, rt ResolvedTheme) {
	geo := computePhoneFrameGeo(vpX, vpY, vpW, vpH, rt.FrameStyle)
	spec := geo.spec

	// 1. Multi-radius studio drop shadow behind hardware chassis.
	wideA := clampByte(132 * rt.ShadowAlphaScale)
	midA := clampByte(118 * rt.ShadowAlphaScale)
	tightA := clampByte(72 * rt.ShadowAlphaScale)
	drawSoftShadowColored(img, geo.outerX, geo.outerY, geo.outerW, geo.outerH, spec.outerRad, 42, 22, wideA, rt.ShadowColor)
	drawSoftShadowColored(img, geo.outerX, geo.outerY, geo.outerW, geo.outerH, spec.outerRad, 18, 10, midA, rt.ShadowColor)
	drawSoftShadowColored(img, geo.outerX, geo.outerY, geo.outerW, geo.outerH, spec.outerRad, 6, 3, tightA, rt.ShadowColor)

	// 2. Machined metallic side hardware buttons.
	drawPhoneSideButtons(img, geo, rt.Dark)

	// 3. Outer brushed titanium (iPhone) or matte aluminum (Pixel) chassis rim.
	drawPhoneChassisRim(img, geo, rt.Dark)

	// 4. Uniform deep obsidian black OLED bezel.
	bezelCol := color.RGBA{R: 9, G: 10, B: 13, A: 255}
	if spec.style == FrameStylePixel {
		bezelCol = color.RGBA{R: 11, G: 12, B: 16, A: 255}
	}
	drawRoundedRect(img, geo.bezelX, geo.bezelY, geo.bezelW, geo.bezelH, spec.bezelRad, bezelCol)
	// Subtle inner bezel rim sheen where glass meets metal.
	drawRoundedRectOutline(img, geo.bezelX, geo.bezelY, geo.bezelW, geo.bezelH, spec.bezelRad, color.RGBA{R: 255, G: 255, B: 255, A: 24})

	// 5. Rounded OLED screen surface (crisp white for high-contrast native chrome & status bar).
	screenBg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	drawRoundedRect(img, geo.screenX, geo.screenY, geo.screenW, geo.screenH, spec.screenRad, screenBg)

	// 6. Native status bar (above web viewport, non-obscuring).
	drawPhoneStatusBar(img, geo, rt)

	// 7. Native home / gesture indicator strip (below web viewport, non-obscuring).
	drawPhoneHomeBar(img, geo, vpY+vpH)
}

func renderPhoneFrameForeground(fg, backdrop *image.RGBA, vpX, vpY, vpW, vpH int, style string) {
	geo := computePhoneFrameGeo(vpX, vpY, vpW, vpH, style)
	spec := geo.spec

	screenCX := float64(geo.screenX) + float64(geo.screenW)*0.5
	screenCY := float64(geo.screenY) + float64(geo.screenH)*0.5
	halfW := float64(geo.screenW) * 0.5
	halfH := float64(geo.screenH) * 0.5
	rf := float64(spec.screenRad)

	b := fg.Bounds()
	x0 := max(b.Min.X, vpX)
	x1 := min(b.Max.X, vpX+vpW)
	y0 := max(b.Min.Y, vpY)
	y1 := min(b.Max.Y, vpY+vpH)

	leftMaxX := min(x1, vpX+spec.screenRad+3)
	rightMinX := max(x0, vpX+vpW-spec.screenRad-3)

	maskCorner := func(rx0, rx1, ry0, ry1 int) {
		for py := ry0; py < ry1; py++ {
			dy := float64(py) + 0.5 - screenCY
			for px := rx0; px < rx1; px++ {
				dx := float64(px) + 0.5 - screenCX
				d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
				if d <= -0.5 {
					continue
				}
				cov := 1.0
				if d < 0.5 {
					cov = d + 0.5
				}
				bg := backdrop.RGBAAt(px, py)
				a := uint8(math.Round(cov * float64(bg.A)))
				if a > 0 {
					pr := uint8(math.Round(cov * float64(bg.R)))
					pg := uint8(math.Round(cov * float64(bg.G)))
					pb := uint8(math.Round(cov * float64(bg.B)))
					if pr > a {
						pr = a
					}
					if pg > a {
						pg = a
					}
					if pb > a {
						pb = a
					}
					fg.SetRGBA(px, py, color.RGBA{R: pr, G: pg, B: pb, A: a})
				}
			}
		}
	}

	// Mask bottom rounded OLED corners overlapping the bottom of the web viewport.
	botMinY := max(y0, geo.screenY+geo.screenH-spec.screenRad-3)
	if botMinY < y1 {
		maskCorner(x0, leftMaxX, botMinY, y1)
		maskCorner(rightMinX, x1, botMinY, y1)
	}
	// Also mask top corners if a custom small statusBarH ever overlaps screenRad.
	topMaxY := min(y1, geo.screenY+spec.screenRad+3)
	if y0 < topMaxY {
		maskCorner(x0, leftMaxX, y0, topMaxY)
		maskCorner(rightMinX, x1, y0, topMaxY)
	}

	// Crisp subtle bezel seal along the rounded OLED screen perimeter.
	drawRoundedRectOutline(fg, geo.screenX, geo.screenY, geo.screenW, geo.screenH, spec.screenRad, color.RGBA{R: 9, G: 10, B: 13, A: 135})
}

func drawPhoneChassisRim(img *image.RGBA, geo phoneFrameGeo, darkBackdrop bool) {
	spec := geo.spec
	b := img.Bounds()
	minX := max(b.Min.X, geo.outerX)
	maxX := min(b.Max.X, geo.outerX+geo.outerW)
	minY := max(b.Min.Y, geo.outerY)
	maxY := min(b.Max.Y, geo.outerY+geo.outerH)
	if minX >= maxX || minY >= maxY {
		return
	}

	// Metallic color palette: iPhone natural/space titanium vs Pixel satin aluminum.
	var edgeBright, midTone, edgeDark color.RGBA
	if spec.style == FrameStylePixel {
		if darkBackdrop {
			edgeBright = color.RGBA{R: 132, G: 140, B: 154, A: 255}
			midTone = color.RGBA{R: 86, G: 92, B: 104, A: 255}
			edgeDark = color.RGBA{R: 58, G: 62, B: 72, A: 255}
		} else {
			edgeBright = color.RGBA{R: 152, G: 160, B: 174, A: 255}
			midTone = color.RGBA{R: 104, G: 112, B: 124, A: 255}
			edgeDark = color.RGBA{R: 72, G: 78, B: 88, A: 255}
		}
	} else {
		// Brushed titanium finish for iPhone.
		if darkBackdrop {
			edgeBright = color.RGBA{R: 158, G: 162, B: 170, A: 255}
			midTone = color.RGBA{R: 108, G: 112, B: 118, A: 255}
			edgeDark = color.RGBA{R: 70, G: 73, B: 79, A: 255}
		} else {
			edgeBright = color.RGBA{R: 174, G: 178, B: 185, A: 255}
			midTone = color.RGBA{R: 124, G: 128, B: 135, A: 255}
			edgeDark = color.RGBA{R: 84, G: 88, B: 95, A: 255}
		}
	}

	cx := float64(geo.outerX) + float64(geo.outerW)*0.5
	cy := float64(geo.outerY) + float64(geo.outerH)*0.5
	halfW := float64(geo.outerW) * 0.5
	halfH := float64(geo.outerH) * 0.5
	rf := float64(spec.outerRad)

	for py := minY; py < maxY; py++ {
		dy := float64(py) + 0.5 - cy
		ty := float64(py-geo.outerY) / float64(max(geo.outerH-1, 1))
		for px := minX; px < maxX; px++ {
			dx := float64(px) + 0.5 - cx
			d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
			if d >= 0.5 {
				continue
			}
			// Metallic shading: subtle brushed sheen near top/left edges transitioning to deeper rim.
			tx := float64(px-geo.outerX) / float64(max(geo.outerW-1, 1))
			diag := tx*0.4 + ty*0.6
			col := lerpRGBA(edgeBright, midTone, math.Min(1.0, diag*1.35))
			if diag > 0.55 {
				col = lerpRGBA(midTone, edgeDark, (diag-0.55)/0.45)
			}
			// Outer rim specular highlight band.
			if d > -1.4 {
				col = lerpRGBA(col, color.RGBA{R: 245, G: 248, B: 255, A: 255}, 0.22*(1.0-ty*0.5))
			}

			cov := 1.0
			if d > -0.5 {
				cov = 0.5 - d
			}
			a := uint8(math.Round(cov * 255.0))
			if a > 0 {
				blendPixel(img, px, py, color.RGBA{R: col.R, G: col.G, B: col.B, A: a})
			}
		}
	}

	// Subtle brushed titanium antenna bands on iPhone side rails.
	if spec.style == FrameStyleIPhone {
		bandCol := color.RGBA{R: 42, G: 45, B: 52, A: 145}
		topBandY := geo.outerY + spec.outerRad + 16
		botBandY := geo.outerY + geo.outerH - spec.outerRad - 19
		drawRect(img, geo.outerX, topBandY, spec.rimWidth, 3, bandCol)
		drawRect(img, geo.outerX+geo.outerW-spec.rimWidth, topBandY, spec.rimWidth, 3, bandCol)
		drawRect(img, geo.outerX, botBandY, spec.rimWidth, 3, bandCol)
		drawRect(img, geo.outerX+geo.outerW-spec.rimWidth, botBandY, spec.rimWidth, 3, bandCol)
	}

	// Crisp 1px outer metallic edge highlight.
	edgeAlpha := uint8(92)
	if !darkBackdrop {
		edgeAlpha = 110
	}
	drawRoundedRectOutline(img, geo.outerX, geo.outerY, geo.outerW, geo.outerH, spec.outerRad, color.RGBA{R: 255, G: 255, B: 255, A: edgeAlpha})
}

func drawPhoneSideButtons(img *image.RGBA, geo phoneFrameGeo, darkBackdrop bool) {
	spec := geo.spec
	drawButton := func(x, y, w, h int, leftSide bool) {
		// Subtle drop shadow behind protruding button.
		drawSoftShadowColored(img, x, y, w, h, 2, 4, 2, 55, color.RGBA{R: 2, G: 6, B: 23, A: 255})

		var topCol, midCol, botCol color.RGBA
		if spec.style == FrameStylePixel {
			topCol = color.RGBA{R: 138, G: 146, B: 160, A: 255}
			midCol = color.RGBA{R: 88, G: 94, B: 106, A: 255}
			botCol = color.RGBA{R: 54, G: 58, B: 68, A: 255}
		} else {
			topCol = color.RGBA{R: 166, G: 170, B: 178, A: 255}
			midCol = color.RGBA{R: 112, G: 116, B: 124, A: 255}
			botCol = color.RGBA{R: 68, G: 72, B: 78, A: 255}
		}
		if !darkBackdrop {
			topCol = lerpRGBA(topCol, color.RGBA{R: 220, G: 225, B: 232, A: 255}, 0.25)
			midCol = lerpRGBA(midCol, color.RGBA{R: 160, G: 166, B: 176, A: 255}, 0.2)
		}

		b := img.Bounds()
		minX := max(b.Min.X, x)
		maxX := min(b.Max.X, x+w)
		minY := max(b.Min.Y, y)
		maxY := min(b.Max.Y, y+h)
		cx := float64(x) + float64(w)*0.5
		cy := float64(y) + float64(h)*0.5
		halfW := float64(w) * 0.5
		halfH := float64(h) * 0.5

		for py := minY; py < maxY; py++ {
			ty := float64(py-y) / float64(max(h-1, 1))
			var col color.RGBA
			if ty < 0.25 {
				col = lerpRGBA(topCol, midCol, ty/0.25)
			} else if ty > 0.78 {
				col = lerpRGBA(midCol, botCol, (ty-0.78)/0.22)
			} else {
				col = midCol
			}
			dy := float64(py) + 0.5 - cy
			for px := minX; px < maxX; px++ {
				dx := float64(px) + 0.5 - cx
				d := sdfRoundedRect(dx, dy, halfW, halfH, 1.8)
				if d >= 0.5 {
					continue
				}
				c := col
				// Outer protruding edge highlight.
				if (leftSide && px == x) || (!leftSide && px == x+w-1) {
					c = lerpRGBA(c, color.RGBA{R: 245, G: 248, B: 255, A: 255}, 0.28)
				}
				cov := 1.0
				if d > -0.5 {
					cov = 0.5 - d
				}
				a := uint8(math.Round(cov * 255.0))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}

	if spec.style == FrameStylePixel {
		// Google Pixel signature right-side layout: Power button above elongated Volume rocker.
		rx := geo.outerX + geo.outerW - 1
		powerY := geo.outerY + int(float64(geo.outerH)*0.225)
		volY := geo.outerY + int(float64(geo.outerH)*0.305)
		drawButton(rx, powerY, 4, 46, false)
		drawButton(rx, volY, 4, 92, false)
		return
	}

	// iPhone layout: Left side Action + Volume Up + Volume Down; Right side Power button.
	lx := geo.outerX - 3
	actionY := geo.outerY + int(float64(geo.outerH)*0.162)
	volUpY := geo.outerY + int(float64(geo.outerH)*0.226)
	volDownY := geo.outerY + int(float64(geo.outerH)*0.298)
	drawButton(lx, actionY, 4, 28, true)
	drawButton(lx, volUpY, 4, 54, true)
	drawButton(lx, volDownY, 4, 54, true)

	rx := geo.outerX + geo.outerW - 1
	powerY := geo.outerY + int(float64(geo.outerH)*0.244)
	drawButton(rx, powerY, 4, 78, false)
}

func drawPhoneStatusBar(img *image.RGBA, geo phoneFrameGeo, rt ResolvedTheme) {
	spec := geo.spec
	ink := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	barTop := geo.screenY
	barH := spec.statusBarH
	midY := float64(barTop) + float64(barH)*0.5

	if spec.style == FrameStylePixel {
		// Centered punch-hole front camera with subtle metallic bezel and lens glint.
		camCX := float64(geo.screenX) + float64(geo.screenW)*0.5
		camCY := midY
		drawCircleAA(img, camCX, camCY, 7.2, color.RGBA{R: 6, G: 7, B: 9, A: 255})
		drawCircleAA(img, camCX, camCY, 5.2, color.RGBA{R: 22, G: 27, B: 38, A: 255})
		drawCircleAA(img, camCX, camCY, 3.3, color.RGBA{R: 11, G: 27, B: 52, A: 255})
		drawCircleAA(img, camCX-1.1, camCY-1.1, 1.15, color.RGBA{R: 186, G: 230, B: 253, A: 195})

		// Crisp "9:41" clock on the left.
		clockFace := mustGetFace(rt.FontPath, fontRoleMedium, 12.5)
		clockFace.drawCenteredInBox(img, geo.screenX+24, barTop, barH, "9:41", ink)

		// Right-side Android status icons: Wi-Fi + Signal bars + vertical battery.
		rightEdge := geo.screenX + geo.screenW - 22
		battW := 9
		battX := rightEdge - battW
		drawPixelBattery(img, battX, midY, ink)

		sigW := 18
		sigX := battX - 8 - sigW
		drawSignalBars(img, sigX, midY+5.5, ink)

		wifiCX := float64(sigX-14) + 0.5
		drawWiFiIcon(img, wifiCX, midY+5.0, ink)
		return
	}

	// iPhone status bar: centered Dynamic Island pill + left "9:41" + right signal/Wi-Fi/battery.
	islandW := 106
	islandH := 28
	islandX := geo.screenX + (geo.screenW-islandW)/2
	islandY := barTop + (barH-islandH)/2 - 1
	islandCY := float64(islandY) + float64(islandH)*0.5

	drawRoundedRect(img, islandX, islandY, islandW, islandH, islandH/2, color.RGBA{R: 6, G: 7, B: 9, A: 255})
	drawRoundedRectOutline(img, islandX, islandY, islandW, islandH, islandH/2, color.RGBA{R: 255, G: 255, B: 255, A: 18})

	// Subtle front camera lens embedded on the right side of Dynamic Island.
	lensCX := float64(islandX+islandW) - 16.0
	lensCY := islandCY
	drawCircleAA(img, lensCX, lensCY, 5.2, color.RGBA{R: 22, G: 26, B: 36, A: 255})
	drawCircleAA(img, lensCX, lensCY, 3.3, color.RGBA{R: 12, G: 28, B: 56, A: 255})
	drawCircleAA(img, lensCX-1.05, lensCY-1.05, 1.15, color.RGBA{R: 147, G: 197, B: 253, A: 195})

	// Left-ear "9:41" clock centered between left bezel curve and Dynamic Island.
	leftEarX := geo.screenX + 20
	leftEarW := max(48, islandX-leftEarX-6)
	clockFace := mustGetFace(rt.FontPath, fontRoleBold, 13.5)
	clockFace.drawCenteredXY(img, leftEarX, barTop, leftEarW, barH, "9:41", ink)

	// Right-ear iOS status icons: signal bars + Wi-Fi arcs + rounded horizontal battery.
	rightEarLeft := islandX + islandW + 8
	rightEarRight := geo.screenX + geo.screenW - 22
	iconsTotalW := 18 + 6 + 15 + 6 + 26 // signal(18) + gap(6) + wifi(15) + gap(6) + battery(26) = 71
	startX := rightEarLeft + max(0, (rightEarRight-rightEarLeft-iconsTotalW)/2)

	drawSignalBars(img, startX, midY+5.5, ink)
	drawWiFiIcon(img, float64(startX+18+6)+7.5, midY+5.0, ink)
	drawIPhoneBattery(img, startX+18+6+15+6, midY, ink)
}

func drawPhoneHomeBar(img *image.RGBA, geo phoneFrameGeo, barTopY int) {
	spec := geo.spec
	barH := spec.homeBarH

	// Subtle 1px top hairline separating web viewport from native home indicator strip,
	// clipped cleanly to the rounded OLED screen.
	screenCX := float64(geo.screenX) + float64(geo.screenW)*0.5
	screenCY := float64(geo.screenY) + float64(geo.screenH)*0.5
	halfW := float64(geo.screenW) * 0.5
	halfH := float64(geo.screenH) * 0.5
	rf := float64(spec.screenRad)
	sepCol := color.RGBA{R: 15, G: 23, B: 42, A: 16}
	if barTopY >= img.Bounds().Min.Y && barTopY < img.Bounds().Max.Y {
		dy := float64(barTopY) + 0.5 - screenCY
		for px := max(img.Bounds().Min.X, geo.screenX); px < min(img.Bounds().Max.X, geo.screenX+geo.screenW); px++ {
			dx := float64(px) + 0.5 - screenCX
			if sdfRoundedRect(dx, dy, halfW, halfH, rf) <= -0.5 {
				blendPixel(img, px, barTopY, sepCol)
			}
		}
	}

	pillW := 134
	pillH := 5
	pillCol := color.RGBA{R: 15, G: 23, B: 42, A: 215}
	if spec.style == FrameStylePixel {
		pillW = 108
		pillH = 4
		pillCol = color.RGBA{R: 15, G: 23, B: 42, A: 185}
	}
	pillW = min(pillW, max(48, geo.screenW/2))
	pillX := geo.screenX + (geo.screenW-pillW)/2
	pillY := barTopY + (barH-pillH)/2
	drawRoundedRect(img, pillX, pillY, pillW, pillH, pillH/2, pillCol)
}

func drawSignalBars(img *image.RGBA, x int, bottomY float64, ink color.RGBA) {
	heights := [4]int{4, 7, 9, 11}
	const barW = 3
	const gap = 2
	for i, h := range heights {
		bx := x + i*(barW+gap)
		by := int(math.Round(bottomY)) - h
		drawRoundedRect(img, bx, by, barW, h, 1, ink)
	}
}

func drawWiFiIcon(img *image.RGBA, cx, bottomY float64, ink color.RGBA) {
	if ink.A == 0 {
		return
	}
	dotCY := bottomY - 1.4
	drawCircleAA(img, cx, dotCY, 1.35, ink)

	b := img.Bounds()
	radii := [3]float64{4.1, 7.0, 9.9}
	const halfStroke = 0.72
	const maxCosAngle = 0.72 // ~44 deg on either side of straight up

	minX := max(b.Min.X, int(math.Floor(cx-12)))
	maxX := min(b.Max.X-1, int(math.Ceil(cx+12)))
	minY := max(b.Min.Y, int(math.Floor(dotCY-12)))
	maxY := min(b.Max.Y-1, int(math.Ceil(dotCY)))

	for py := minY; py <= maxY; py++ {
		dy := float64(py) + 0.5 - dotCY
		if dy > 0.5 {
			continue
		}
		for px := minX; px <= maxX; px++ {
			dx := float64(px) + 0.5 - cx
			dist := math.Hypot(dx, dy)
			if dist < 2.2 || dist > 11.8 {
				continue
			}
			// Upward vector is (0, -1), so cos(theta) = -dy / dist.
			cosA := -dy / dist
			if cosA < maxCosAngle-0.08 {
				continue
			}
			angCov := smoothstep(maxCosAngle-0.06, maxCosAngle+0.04, cosA)
			var bestCov float64
			for _, r := range radii {
				ring := math.Abs(dist - r)
				if ring < halfStroke+0.8 {
					c := 1.0 - smoothstep(halfStroke-0.25, halfStroke+0.65, ring)
					if c > bestCov {
						bestCov = c
					}
				}
			}
			cov := bestCov * angCov
			if cov > 0.01 {
				a := uint8(math.Round(cov * float64(ink.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: ink.R, G: ink.G, B: ink.B, A: a})
				}
			}
		}
	}
}

func drawIPhoneBattery(img *image.RGBA, x int, cy float64, ink color.RGBA) {
	const bodyW = 23
	const bodyH = 11
	topY := int(math.Round(cy - float64(bodyH)*0.5))
	outlineCol := color.RGBA{R: ink.R, G: ink.G, B: ink.B, A: 160}
	drawRoundedRectOutline(img, x, topY, bodyW, bodyH, 3, outlineCol)
	// Charge level fill (~88%).
	drawRoundedRect(img, x+2, topY+2, bodyW-6, bodyH-4, 1, ink)
	// Right positive terminal nub.
	nubY := int(math.Round(cy - 2.0))
	drawRoundedRect(img, x+bodyW+1, nubY, 2, 4, 1, outlineCol)
}

func drawPixelBattery(img *image.RGBA, x int, cy float64, ink color.RGBA) {
	const bodyW = 8
	const bodyH = 10
	topY := int(math.Round(cy - float64(bodyH)*0.5 + 1))
	// Top terminal cap.
	drawRoundedRect(img, x+2, topY-2, 4, 2, 1, ink)
	// Vertical battery body.
	drawRoundedRect(img, x, topY, bodyW, bodyH, 1, ink)
}

// drawLockIcon renders a crisp 9x10 anti-aliased padlock glyph for the neutral
// "browser" frame style URL bar.
func drawLockIcon(img *image.RGBA, cx, cy float64, c color.RGBA) {
	if c.A == 0 {
		return
	}
	// Padlock body (rounded rectangle below center).
	bx := int(math.Round(cx - 4))
	by := int(math.Round(cy - 1))
	drawRoundedRect(img, bx, by, 8, 6, 1, c)

	// Shackle arc above the body.
	b := img.Bounds()
	arcCX := cx
	arcCY := cy - 1.2
	const outerR = 3.0
	const strokeHalf = 0.65
	minX := max(b.Min.X, int(math.Floor(arcCX-5)))
	maxX := min(b.Max.X-1, int(math.Ceil(arcCX+5)))
	minY := max(b.Min.Y, int(math.Floor(arcCY-5)))
	maxY := min(b.Max.Y-1, int(math.Ceil(arcCY)))
	for py := minY; py <= maxY; py++ {
		dy := float64(py) + 0.5 - arcCY
		for px := minX; px <= maxX; px++ {
			dx := float64(px) + 0.5 - arcCX
			dist := math.Hypot(dx, dy)
			ring := math.Abs(dist - outerR)
			if ring < strokeHalf+0.7 {
				cov := 1 - smoothstep(strokeHalf-0.3, strokeHalf+0.6, ring)
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

// RoleAccentColor returns the deterministic UI accent color for role.
func RoleAccentColor(role string) color.RGBA {
	return roleAccentColor(role)
}

// EncodePNG encodes img as a PNG byte slice using fast compression.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WritePNG atomically writes img as a PNG file at path.
func WritePNG(path string, img image.Image) error {
	data, err := EncodePNG(img)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func roleAccentColor(role string) color.RGBA {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "admin", "owner", "superadmin":
		return color.RGBA{R: 99, G: 102, B: 241, A: 255} // Indigo
	case "manager", "staff", "editor":
		return color.RGBA{R: 14, G: 165, B: 233, A: 255} // Sky
	case "member", "user":
		return color.RGBA{R: 16, G: 185, B: 129, A: 255} // Emerald
	case "customer", "client":
		return color.RGBA{R: 245, G: 158, B: 11, A: 255} // Amber
	case "lifecycle-chains":
		return color.RGBA{R: 168, G: 85, B: 247, A: 255} // Purple
	default:
		return color.RGBA{R: 99, G: 102, B: 241, A: 255} // Indigo
	}
}

func lerpRGBA(a, b color.RGBA, t float64) color.RGBA {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return color.RGBA{
		R: uint8(float64(a.R) + (float64(b.R)-float64(a.R))*t),
		G: uint8(float64(a.G) + (float64(b.G)-float64(a.G))*t),
		B: uint8(float64(a.B) + (float64(b.B)-float64(a.B))*t),
		A: uint8(float64(a.A) + (float64(b.A)-float64(a.A))*t),
	}
}

func drawRect(img *image.RGBA, x, y, w, h int, c color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	rect := image.Rect(x, y, x+w, y+h).Intersect(img.Bounds())
	if rect.Empty() {
		return
	}
	draw.Draw(img, rect, &image.Uniform{C: color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}}, image.Point{}, draw.Over)
}

func drawRoundedRect(img *image.RGBA, x, y, w, h, r int, c color.RGBA) {
	if w <= 0 || h <= 0 || c.A == 0 {
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	if r < 0 {
		r = 0
	}
	b := img.Bounds()
	minX := max(b.Min.X, x)
	maxX := min(b.Max.X, x+w)
	minY := max(b.Min.Y, y)
	maxY := min(b.Max.Y, y+h)
	if minX >= maxX || minY >= maxY {
		return
	}
	cx := float64(x) + float64(w)*0.5
	cy := float64(y) + float64(h)*0.5
	halfW := float64(w) * 0.5
	halfH := float64(h) * 0.5
	rf := float64(r)

	for py := minY; py < maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px < maxX; px++ {
			dx := float64(px) + 0.5 - cx
			if math.Abs(dx) <= halfW-rf-1 || math.Abs(dy) <= halfH-rf-1 {
				blendPixel(img, px, py, c)
				continue
			}
			d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
			if d <= -0.5 {
				blendPixel(img, px, py, c)
			} else if d < 0.5 {
				cov := 0.5 - d
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

func drawTopRoundedRect(img *image.RGBA, x, y, w, h, r int, c color.RGBA) {
	if w <= 0 || h <= 0 || c.A == 0 {
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h {
		r = h
	}
	b := img.Bounds()
	minX := max(b.Min.X, x)
	maxX := min(b.Max.X, x+w)
	minY := max(b.Min.Y, y)
	maxY := min(b.Max.Y, y+h)
	if minX >= maxX || minY >= maxY {
		return
	}
	cx := float64(x) + float64(w)*0.5
	cy := float64(y) + float64(h+r)*0.5
	halfW := float64(w) * 0.5
	halfH := float64(h+r) * 0.5
	rf := float64(r)

	for py := minY; py < maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px < maxX; px++ {
			if py >= y+r {
				blendPixel(img, px, py, c)
				continue
			}
			dx := float64(px) + 0.5 - cx
			d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
			if d <= -0.5 {
				blendPixel(img, px, py, c)
			} else if d < 0.5 {
				cov := 0.5 - d
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

func drawRoundedRectOutline(img *image.RGBA, x, y, w, h, r int, c color.RGBA) {
	if w <= 2 || h <= 2 || c.A == 0 {
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	if r < 0 {
		r = 0
	}
	b := img.Bounds()
	minX := max(b.Min.X, x-1)
	maxX := min(b.Max.X, x+w+1)
	minY := max(b.Min.Y, y-1)
	maxY := min(b.Max.Y, y+h+1)
	if minX >= maxX || minY >= maxY {
		return
	}
	cx := float64(x) + float64(w)*0.5
	cy := float64(y) + float64(h)*0.5
	halfW := float64(w) * 0.5
	halfH := float64(h) * 0.5
	rf := float64(r)

	for py := minY; py < maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px < maxX; px++ {
			dx := float64(px) + 0.5 - cx
			if math.Abs(dx) < halfW-rf-2 && math.Abs(dy) < halfH-rf-2 {
				continue
			}
			d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
			edgeDist := math.Abs(d + 0.5)
			if edgeDist < 1.0 {
				cov := 1.0 - edgeDist
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

func drawSoftShadow(img *image.RGBA, x, y, w, h, r, spread, offsetY int, maxAlpha uint8) {
	drawSoftShadowColored(img, x, y, w, h, r, spread, offsetY, maxAlpha, color.RGBA{R: 2, G: 6, B: 23, A: 255})
}

func drawSoftShadowColored(img *image.RGBA, x, y, w, h, r, spread, offsetY int, maxAlpha uint8, shadowCol color.RGBA) {
	if w <= 0 || h <= 0 || spread <= 0 || maxAlpha == 0 {
		return
	}
	b := img.Bounds()
	sx := x
	sy := y + offsetY
	minX := max(b.Min.X, sx-spread)
	maxX := min(b.Max.X, sx+w+spread)
	minY := max(b.Min.Y, sy-spread)
	maxY := min(b.Max.Y, sy+h+spread)
	if minX >= maxX || minY >= maxY {
		return
	}
	cx := float64(sx) + float64(w)*0.5
	cy := float64(sy) + float64(h)*0.5
	halfW := float64(w) * 0.5
	halfH := float64(h) * 0.5
	rf := float64(min(r, min(w/2, h/2)))
	sp := float64(spread)

	for py := minY; py < maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px < maxX; px++ {
			dx := float64(px) + 0.5 - cx
			d := sdfRoundedRect(dx, dy, halfW, halfH, rf)
			if d >= sp {
				continue
			}
			var cov float64
			if d <= 0 {
				cov = 1.0
			} else {
				t := 1.0 - d/sp
				cov = t * t * t
			}
			a := uint8(math.Round(cov * float64(maxAlpha)))
			if a > 0 {
				blendPixel(img, px, py, color.RGBA{R: shadowCol.R, G: shadowCol.G, B: shadowCol.B, A: a})
			}
		}
	}
}

func drawCircleAA(img *image.RGBA, cx, cy, r float64, c color.RGBA) {
	if r <= 0 || c.A == 0 {
		return
	}
	b := img.Bounds()
	minX := max(b.Min.X, int(math.Floor(cx-r-1)))
	maxX := min(b.Max.X-1, int(math.Ceil(cx+r+1)))
	minY := max(b.Min.Y, int(math.Floor(cy-r-1)))
	maxY := min(b.Max.Y-1, int(math.Ceil(cy+r+1)))
	for py := minY; py <= maxY; py++ {
		dy := float64(py) + 0.5 - cy
		for px := minX; px <= maxX; px++ {
			dx := float64(px) + 0.5 - cx
			d := math.Hypot(dx, dy) - r
			if d <= -0.5 {
				blendPixel(img, px, py, c)
			} else if d < 0.5 {
				cov := 0.5 - d
				a := uint8(math.Round(cov * float64(c.A)))
				if a > 0 {
					blendPixel(img, px, py, color.RGBA{R: c.R, G: c.G, B: c.B, A: a})
				}
			}
		}
	}
}

// blendPixel composites a straight (non-premultiplied) RGBA source pixel onto
// premultiplied *image.RGBA dst using Porter-Duff source-over, preserving the
// image.RGBA premultiplied-alpha invariant (R,G,B <= A) required by png.Encode
// and image/draw.
func blendPixel(img *image.RGBA, x, y int, src color.RGBA) {
	if src.A == 0 {
		return
	}
	if src.A == 255 {
		img.SetRGBA(x, y, src)
		return
	}
	sa := uint32(src.A)
	invSA := 255 - sa
	sr := (uint32(src.R)*sa + 127) / 255
	sg := (uint32(src.G)*sa + 127) / 255
	sb := (uint32(src.B)*sa + 127) / 255

	dst := img.RGBAAt(x, y)
	outR := sr + (uint32(dst.R)*invSA+127)/255
	outG := sg + (uint32(dst.G)*invSA+127)/255
	outB := sb + (uint32(dst.B)*invSA+127)/255
	outA := sa + (uint32(dst.A)*invSA+127)/255
	if outA > 255 {
		outA = 255
	}
	if outR > outA {
		outR = outA
	}
	if outG > outA {
		outG = outA
	}
	if outB > outA {
		outB = outA
	}
	img.SetRGBA(x, y, color.RGBA{R: uint8(outR), G: uint8(outG), B: uint8(outB), A: uint8(outA)})
}
