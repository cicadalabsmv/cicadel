package video

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

// RenderIntroCard renders a clean dark-slate intro title card PNG image for a
// workflow chapter with an accent bar, role badge, workflow ID + feature title,
// and word-wrapped requirement story.
func RenderIntroCard(width, height int, role, workflowID, title, story string) (*image.RGBA, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video: invalid intro card dimensions %dx%d", width, height)
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	// Subtle vertical dark-slate gradient (#0f172a -> #182338).
	topR, topG, topB := 15.0, 23.0, 42.0
	botR, botG, botB := 24.0, 35.0, 56.0
	for y := 0; y < height; y++ {
		t := float64(y) / float64(max(height-1, 1))
		c := color.RGBA{
			R: uint8(topR + (botR-topR)*t),
			G: uint8(topG + (botG-topG)*t),
			B: uint8(topB + (botB-topB)*t),
			A: 255,
		}
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}

	accent := roleAccentColor(role)

	// Top horizontal accent gradient bar.
	barH := max(6, height/96)
	for y := 0; y < barH && y < height; y++ {
		for x := 0; x < width; x++ {
			t := float64(x) / float64(max(width-1, 1))
			c := lerpRGBA(accent, color.RGBA{R: 129, G: 140, B: 248, A: 255}, t)
			img.SetRGBA(x, y, c)
		}
	}

	padX := max(24, width/14)
	contentW := max(120, width-2*padX)
	compact := width < 640

	// Determine crisp integer font scales based on viewport width.
	pillScale := 2
	titleScale := 4
	storyScale := 3
	footerScale := 2
	if compact {
		pillScale = 2
		titleScale = 2
		storyScale = 2
		footerScale = 1
	} else if width < 960 {
		titleScale = 3
		storyScale = 2
	}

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

	titleLines := wrapText(heading, contentW, titleScale)
	if len(titleLines) > 3 {
		titleLines = append(titleLines[:2], truncateText(titleLines[2], contentW, titleScale))
	}
	storyLines := wrapText(strings.TrimSpace(story), contentW, storyScale)
	maxStoryLines := 5
	if compact {
		maxStoryLines = 6
	}
	if len(storyLines) > maxStoryLines {
		storyLines = append(storyLines[:maxStoryLines-1], truncateText(storyLines[maxStoryLines-1], contentW, storyScale))
	}

	// Compute total vertical content block height to center visually.
	pillH := glyphH*pillScale + 18
	titleLineH := glyphH*titleScale + titleScale*5
	storyLineH := glyphH*storyScale + storyScale*5
	blockH := pillH + 28 + len(titleLines)*titleLineH
	if len(storyLines) > 0 {
		blockH += 26 + len(storyLines)*storyLineH
	}
	curY := max(barH+28, (height-blockH)/2-16)

	// Role pill badge.
	pillTextW := measureText(roleLabel, pillScale)
	pillW := pillTextW + 32
	pillBg := color.RGBA{
		R: uint8(min(255, int(accent.R)/3+18)),
		G: uint8(min(255, int(accent.G)/3+24)),
		B: uint8(min(255, int(accent.B)/3+42)),
		A: 255,
	}
	drawRoundedRect(img, padX, curY, pillW, pillH, pillH/2, pillBg)
	drawRoundedRectOutline(img, padX, curY, pillW, pillH, pillH/2, accent)
	drawText(img, padX+16, curY+(pillH-glyphH*pillScale)/2, roleLabel, pillScale, color.RGBA{R: 241, G: 245, B: 249, A: 255})
	curY += pillH + 28

	// Heading lines with subtle drop shadow.
	titleColor := color.RGBA{R: 248, G: 250, B: 252, A: 255}
	shadowColor := color.RGBA{R: 2, G: 6, B: 23, A: 180}
	for _, line := range titleLines {
		drawText(img, padX+2, curY+2, line, titleScale, shadowColor)
		drawText(img, padX, curY, line, titleScale, titleColor)
		curY += titleLineH
	}

	// Divider + story text.
	if len(storyLines) > 0 {
		curY += 10
		divW := min(contentW, max(96, width/5))
		drawRect(img, padX, curY, divW, 3, accent)
		curY += 20
		storyColor := color.RGBA{R: 203, G: 213, B: 225, A: 255}
		for _, line := range storyLines {
			drawText(img, padX, curY, line, storyScale, storyColor)
			curY += storyLineH
		}
	}

	// Subtle bottom metadata bar.
	footerY := height - max(28, glyphH*footerScale+18)
	drawRect(img, padX, footerY-12, contentW, 1, color.RGBA{R: 51, G: 65, B: 85, A: 180})
	drawText(img, padX, footerY, "Cicadel Workflow E2E", footerScale, color.RGBA{R: 148, G: 163, B: 184, A: 255})

	return img, nil
}

// RenderOverlayBar renders a full-frame transparent RGBA image with a crisp
// semi-transparent lower-third feature bar displaying the role pill, workflow
// ID, feature title, and optional active step caption.
func RenderOverlayBar(width, height int, role, workflowID, title, stepCaption string) (*image.RGBA, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("video: invalid overlay dimensions %dx%d", width, height)
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	compact := width < 640
	scale := 2
	if compact {
		scale = 1
	}

	hasStep := strings.TrimSpace(stepCaption) != ""
	barH := 52
	if compact {
		barH = 40
		if hasStep {
			barH = 58
		}
	}
	if barH > height/3 {
		barH = max(24, height/3)
	}
	barY := height - barH

	// Semi-transparent dark-slate backdrop (#0f172a @ 88%).
	drawRect(img, 0, barY, width, barH, color.RGBA{R: 15, G: 23, B: 42, A: 224})

	accent := roleAccentColor(role)
	// Crisp 2px top accent line.
	drawRect(img, 0, barY, width, 2, accent)

	padX := 16
	if compact {
		padX = 10
	}

	roleLabel := strings.ToUpper(strings.TrimSpace(role))
	if roleLabel == "" {
		roleLabel = "PUBLIC"
	}

	pillPadX := 10
	pillH := glyphH*scale + 10
	pillW := measureText(roleLabel, scale) + pillPadX*2
	pillY := barY + (barH-pillH)/2
	if compact && hasStep {
		pillY = barY + 6
	}

	pillBg := color.RGBA{
		R: uint8(min(255, int(accent.R)/3+20)),
		G: uint8(min(255, int(accent.G)/3+26)),
		B: uint8(min(255, int(accent.B)/3+44)),
		A: 245,
	}
	drawRoundedRect(img, padX, pillY, pillW, pillH, pillH/2, pillBg)
	drawRoundedRectOutline(img, padX, pillY, pillW, pillH, pillH/2, accent)
	drawText(img, padX+pillPadX, pillY+(pillH-glyphH*scale)/2, roleLabel, scale, color.RGBA{R: 248, G: 250, B: 252, A: 255})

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
	textY := barY + (barH-glyphH*scale)/2
	if compact && hasStep {
		textY = pillY + (pillH-glyphH*scale)/2
	}

	stepText := strings.TrimSpace(stepCaption)
	if !hasStep {
		avail := max(40, width-textX-padX)
		featureText = truncateText(featureText, avail, scale)
		drawText(img, textX, textY, featureText, scale, color.RGBA{R: 241, G: 245, B: 249, A: 255})
		return img, nil
	}

	if compact {
		// Two-line compact layout on narrow/mobile viewports.
		availTop := max(40, width-textX-padX)
		featureText = truncateText(featureText, availTop, scale)
		drawText(img, textX, textY, featureText, scale, color.RGBA{R: 241, G: 245, B: 249, A: 255})

		stepLabel := "\u2192 " + stepText
		stepLabel = truncateText(stepLabel, max(40, width-2*padX), scale)
		stepY := barY + barH - glyphH*scale - 8
		drawText(img, padX, stepY, stepLabel, scale, color.RGBA{R: 56, G: 189, B: 248, A: 255})
		return img, nil
	}

	// Wide layout: feature title on left, step caption pill on right.
	maxStepW := max(120, (width-textX-padX)*45/100)
	stepDisplay := truncateText(stepText, maxStepW-24, scale)
	stepPillW := measureText(stepDisplay, scale) + 24
	stepPillH := pillH
	stepPillX := width - padX - stepPillW
	stepPillY := barY + (barH-stepPillH)/2

	availFeature := max(40, stepPillX-textX-16)
	featureText = truncateText(featureText, availFeature, scale)
	drawText(img, textX, textY, featureText, scale, color.RGBA{R: 241, G: 245, B: 249, A: 255})

	stepBg := color.RGBA{R: 30, G: 41, B: 59, A: 245}
	stepBorder := color.RGBA{R: 56, G: 189, B: 248, A: 220}
	drawRoundedRect(img, stepPillX, stepPillY, stepPillW, stepPillH, 6, stepBg)
	drawRoundedRectOutline(img, stepPillX, stepPillY, stepPillW, stepPillH, 6, stepBorder)
	drawText(img, stepPillX+12, stepPillY+(stepPillH-glyphH*scale)/2, stepDisplay, scale, color.RGBA{R: 186, G: 230, B: 253, A: 255})

	return img, nil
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
	draw.Draw(img, rect, &image.Uniform{C: c}, image.Point{}, draw.Over)
}

func drawRoundedRect(img *image.RGBA, x, y, w, h, r int, c color.RGBA) {
	if w <= 0 || h <= 0 {
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	b := img.Bounds()
	for dy := 0; dy < h; dy++ {
		py := y + dy
		if py < b.Min.Y || py >= b.Max.Y {
			continue
		}
		for dx := 0; dx < w; dx++ {
			px := x + dx
			if px < b.Min.X || px >= b.Max.X {
				continue
			}
			if inRoundedRect(dx, dy, w, h, r) {
				blendPixel(img, px, py, c)
			}
		}
	}
}

func drawRoundedRectOutline(img *image.RGBA, x, y, w, h, r int, c color.RGBA) {
	if w <= 2 || h <= 2 {
		return
	}
	if r > w/2 {
		r = w / 2
	}
	if r > h/2 {
		r = h / 2
	}
	b := img.Bounds()
	for dy := 0; dy < h; dy++ {
		py := y + dy
		if py < b.Min.Y || py >= b.Max.Y {
			continue
		}
		for dx := 0; dx < w; dx++ {
			px := x + dx
			if px < b.Min.X || px >= b.Max.X {
				continue
			}
			if inRoundedRect(dx, dy, w, h, r) && !inRoundedRect(dx-1, dy-1, w-2, h-2, max(0, r-1)) {
				blendPixel(img, px, py, c)
			}
		}
	}
}

func inRoundedRect(dx, dy, w, h, r int) bool {
	if dx < 0 || dy < 0 || dx >= w || dy >= h {
		return false
	}
	if r <= 0 {
		return true
	}
	var cx, cy int
	switch {
	case dx < r && dy < r:
		cx, cy = r, r
	case dx >= w-r && dy < r:
		cx, cy = w-r-1, r
	case dx < r && dy >= h-r:
		cx, cy = r, h-r-1
	case dx >= w-r && dy >= h-r:
		cx, cy = w-r-1, h-r-1
	default:
		return true
	}
	ox := dx - cx
	oy := dy - cy
	return ox*ox+oy*oy <= r*r
}

func blendPixel(img *image.RGBA, x, y int, src color.RGBA) {
	if src.A == 255 {
		img.SetRGBA(x, y, src)
		return
	}
	if src.A == 0 {
		return
	}
	dst := img.RGBAAt(x, y)
	sa := uint32(src.A)
	da := uint32(dst.A)
	invSA := 255 - sa
	outA := sa + (da*invSA)/255
	if outA == 0 {
		return
	}
	r := (uint32(src.R)*sa + uint32(dst.R)*da*invSA/255) / outA
	g := (uint32(src.G)*sa + uint32(dst.G)*da*invSA/255) / outA
	bl := (uint32(src.B)*sa + uint32(dst.B)*da*invSA/255) / outA
	img.SetRGBA(x, y, color.RGBA{R: uint8(r), G: uint8(g), B: uint8(bl), A: uint8(outA)})
}

// Built-in crisp 5x7 bitmap font (printable ASCII + select punctuation).
// Each glyph has 7 rows, each row's low 5 bits encode pixels left-to-right (bit 4 = leftmost).
const (
	glyphW   = 5
	glyphH   = 7
	glyphGap = 1
)

func charAdvance(scale int) int {
	return (glyphW + glyphGap) * scale
}

func measureText(s string, scale int) int {
	runes := []rune(s)
	if len(runes) == 0 {
		return 0
	}
	return len(runes)*charAdvance(scale) - glyphGap*scale
}

func drawText(img *image.RGBA, x, y int, s string, scale int, c color.RGBA) {
	if scale < 1 {
		scale = 1
	}
	adv := charAdvance(scale)
	b := img.Bounds()
	curX := x
	for _, r := range s {
		g := lookupGlyph(r)
		for row := 0; row < glyphH; row++ {
			bits := g[row]
			if bits == 0 {
				continue
			}
			for col := 0; col < glyphW; col++ {
				if bits&(1<<(glyphW-1-col)) == 0 {
					continue
				}
				for sy := 0; sy < scale; sy++ {
					py := y + row*scale + sy
					if py < b.Min.Y || py >= b.Max.Y {
						continue
					}
					for sx := 0; sx < scale; sx++ {
						px := curX + col*scale + sx
						if px < b.Min.X || px >= b.Max.X {
							continue
						}
						blendPixel(img, px, py, c)
					}
				}
			}
		}
		curX += adv
	}
}

func wrapText(s string, maxWidth, scale int) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	adv := charAdvance(scale)
	maxChars := max(8, (maxWidth+glyphGap*scale)/adv)

	var lines []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := ""
		for _, w := range words {
			wRunes := []rune(w)
			if cur == "" {
				if len(wRunes) <= maxChars {
					cur = w
				} else {
					for len(wRunes) > maxChars {
						lines = append(lines, string(wRunes[:maxChars]))
						wRunes = wRunes[maxChars:]
					}
					cur = string(wRunes)
				}
				continue
			}
			if len([]rune(cur))+1+len(wRunes) <= maxChars {
				cur += " " + w
			} else {
				lines = append(lines, cur)
				if len(wRunes) <= maxChars {
					cur = w
				} else {
					for len(wRunes) > maxChars {
						lines = append(lines, string(wRunes[:maxChars]))
						wRunes = wRunes[maxChars:]
					}
					cur = string(wRunes)
				}
			}
		}
		if cur != "" {
			lines = append(lines, cur)
		}
	}
	return lines
}

func truncateText(s string, maxWidth, scale int) string {
	adv := charAdvance(scale)
	maxChars := max(1, (maxWidth+glyphGap*scale)/adv)
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	if maxChars <= 3 {
		return string(runes[:maxChars])
	}
	return strings.TrimSpace(string(runes[:maxChars-1])) + "\u2026"
}

func lookupGlyph(r rune) [7]uint8 {
	if g, ok := font5x7[r]; ok {
		return g
	}
	// Map common typographic quotes/dashes to ASCII equivalents.
	switch r {
	case '\u2018', '\u2019':
		return font5x7['\'']
	case '\u201c', '\u201d':
		return font5x7['"']
	case '\u2013', '\u2014':
		return font5x7['-']
	case '\u2022':
		return font5x7['\u00b7']
	default:
		return font5x7['?']
	}
}

var font5x7 = map[rune][7]uint8{
	' ':      {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	'!':      {0x04, 0x04, 0x04, 0x04, 0x04, 0x00, 0x04},
	'"':      {0x0A, 0x0A, 0x0A, 0x00, 0x00, 0x00, 0x00},
	'#':      {0x0A, 0x1F, 0x0A, 0x0A, 0x1F, 0x0A, 0x00},
	'$':      {0x04, 0x0F, 0x14, 0x0E, 0x05, 0x1E, 0x04},
	'%':      {0x18, 0x19, 0x02, 0x04, 0x08, 0x13, 0x03},
	'&':      {0x0C, 0x12, 0x14, 0x08, 0x15, 0x12, 0x0D},
	'\'':     {0x04, 0x04, 0x08, 0x00, 0x00, 0x00, 0x00},
	'(':      {0x02, 0x04, 0x08, 0x08, 0x08, 0x04, 0x02},
	')':      {0x08, 0x04, 0x02, 0x02, 0x02, 0x04, 0x08},
	'*':      {0x00, 0x04, 0x15, 0x0E, 0x15, 0x04, 0x00},
	'+':      {0x00, 0x04, 0x04, 0x1F, 0x04, 0x04, 0x00},
	',':      {0x00, 0x00, 0x00, 0x00, 0x04, 0x04, 0x08},
	'-':      {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'.':      {0x00, 0x00, 0x00, 0x00, 0x00, 0x0C, 0x0C},
	'/':      {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	'0':      {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1':      {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2':      {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3':      {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
	'4':      {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5':      {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6':      {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7':      {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8':      {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9':      {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	':':      {0x00, 0x0C, 0x0C, 0x00, 0x0C, 0x0C, 0x00},
	';':      {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x08},
	'<':      {0x02, 0x04, 0x08, 0x10, 0x08, 0x04, 0x02},
	'=':      {0x00, 0x00, 0x1F, 0x00, 0x1F, 0x00, 0x00},
	'>':      {0x08, 0x04, 0x02, 0x01, 0x02, 0x04, 0x08},
	'?':      {0x0E, 0x11, 0x01, 0x02, 0x04, 0x00, 0x04},
	'@':      {0x0E, 0x11, 0x17, 0x15, 0x17, 0x10, 0x0E},
	'A':      {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B':      {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C':      {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D':      {0x1E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x1E},
	'E':      {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F':      {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G':      {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H':      {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I':      {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J':      {0x07, 0x02, 0x02, 0x02, 0x02, 0x12, 0x0C},
	'K':      {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L':      {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M':      {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N':      {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O':      {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P':      {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q':      {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R':      {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S':      {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T':      {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U':      {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V':      {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W':      {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X':      {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y':      {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z':      {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
	'[':      {0x0E, 0x08, 0x08, 0x08, 0x08, 0x08, 0x0E},
	'\\':     {0x10, 0x08, 0x08, 0x04, 0x02, 0x02, 0x01},
	']':      {0x0E, 0x02, 0x02, 0x02, 0x02, 0x02, 0x0E},
	'^':      {0x04, 0x0A, 0x11, 0x00, 0x00, 0x00, 0x00},
	'_':      {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x1F},
	'`':      {0x08, 0x04, 0x02, 0x00, 0x00, 0x00, 0x00},
	'a':      {0x00, 0x00, 0x0E, 0x01, 0x0F, 0x11, 0x0F},
	'b':      {0x10, 0x10, 0x1E, 0x11, 0x11, 0x11, 0x1E},
	'c':      {0x00, 0x00, 0x0E, 0x11, 0x10, 0x11, 0x0E},
	'd':      {0x01, 0x01, 0x0F, 0x11, 0x11, 0x11, 0x0F},
	'e':      {0x00, 0x00, 0x0E, 0x11, 0x1F, 0x10, 0x0E},
	'f':      {0x06, 0x08, 0x1E, 0x08, 0x08, 0x08, 0x08},
	'g':      {0x00, 0x00, 0x0F, 0x11, 0x0F, 0x01, 0x0E},
	'h':      {0x10, 0x10, 0x1E, 0x11, 0x11, 0x11, 0x11},
	'i':      {0x04, 0x00, 0x0C, 0x04, 0x04, 0x04, 0x0E},
	'j':      {0x02, 0x00, 0x06, 0x02, 0x02, 0x12, 0x0C},
	'k':      {0x10, 0x10, 0x12, 0x14, 0x18, 0x14, 0x12},
	'l':      {0x0C, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'm':      {0x00, 0x00, 0x1A, 0x15, 0x15, 0x11, 0x11},
	'n':      {0x00, 0x00, 0x1E, 0x11, 0x11, 0x11, 0x11},
	'o':      {0x00, 0x00, 0x0E, 0x11, 0x11, 0x11, 0x0E},
	'p':      {0x00, 0x00, 0x1E, 0x11, 0x1E, 0x10, 0x10},
	'q':      {0x00, 0x00, 0x0F, 0x11, 0x0F, 0x01, 0x01},
	'r':      {0x00, 0x00, 0x16, 0x19, 0x10, 0x10, 0x10},
	's':      {0x00, 0x00, 0x0F, 0x10, 0x0E, 0x01, 0x1E},
	't':      {0x08, 0x08, 0x1E, 0x08, 0x08, 0x09, 0x06},
	'u':      {0x00, 0x00, 0x11, 0x11, 0x11, 0x11, 0x0F},
	'v':      {0x00, 0x00, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'w':      {0x00, 0x00, 0x11, 0x11, 0x15, 0x15, 0x0A},
	'x':      {0x00, 0x00, 0x11, 0x0A, 0x04, 0x0A, 0x11},
	'y':      {0x00, 0x00, 0x11, 0x11, 0x0F, 0x01, 0x0E},
	'z':      {0x00, 0x00, 0x1F, 0x02, 0x04, 0x08, 0x1F},
	'{':      {0x02, 0x04, 0x04, 0x08, 0x04, 0x04, 0x02},
	'|':      {0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'}':      {0x08, 0x04, 0x04, 0x02, 0x04, 0x04, 0x08},
	'~':      {0x00, 0x00, 0x08, 0x15, 0x02, 0x00, 0x00},
	'\u00b7': {0x00, 0x00, 0x00, 0x04, 0x00, 0x00, 0x00}, // middle dot ·
	'\u2192': {0x00, 0x04, 0x02, 0x1F, 0x02, 0x04, 0x00}, // right arrow →
	'\u2026': {0x00, 0x00, 0x00, 0x00, 0x00, 0x15, 0x00}, // ellipsis …
}
