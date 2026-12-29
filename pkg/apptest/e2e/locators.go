package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

type locatorStep struct {
	Kind string `json:"kind"` // css, role, label, text, placeholder, testid
	Val  string `json:"val"`
	Name string `json:"name,omitempty"`
}

// Locator is an auto-waiting, strict-mode semantic element locator.
type Locator struct {
	page    *Page
	steps   []locatorStep
	nth     int // -1 means strict single-match mode; >= 0 selects 0-based index
	timeout time.Duration
}

// ByRole locates elements by ARIA role (implicit or explicit) and optional
// accessible name substring.
func (p *Page) ByRole(role string, name ...string) *Locator {
	n := ""
	if len(name) > 0 {
		n = name[0]
	}
	return p.newLocator(locatorStep{Kind: "role", Val: role, Name: n})
}

// ByLabel locates a form control associated with a <label> or aria-label.
func (p *Page) ByLabel(label string) *Locator {
	return p.newLocator(locatorStep{Kind: "label", Val: label})
}

// ByText locates elements whose normalized visible text contains text.
func (p *Page) ByText(text string) *Locator {
	return p.newLocator(locatorStep{Kind: "text", Val: text})
}

// ByPlaceholder locates inputs/textareas matching placeholder text.
func (p *Page) ByPlaceholder(text string) *Locator {
	return p.newLocator(locatorStep{Kind: "placeholder", Val: text})
}

// ByTestID locates elements with data-testid="<id>".
func (p *Page) ByTestID(id string) *Locator {
	return p.newLocator(locatorStep{Kind: "testid", Val: id})
}

// Locator creates a CSS-selector locator rooted at the document.
func (p *Page) Locator(css string) *Locator {
	return p.newLocator(locatorStep{Kind: "css", Val: css})
}

// Banner scopes a locator to the page banner landmark (<header> or [role="banner"]).
func (p *Page) Banner() *Locator {
	return p.Locator(`header, [role="banner"]`).First()
}

// Main scopes a locator to the main landmark (<main> or [role="main"]).
func (p *Page) Main() *Locator {
	return p.Locator(`main, [role="main"]`).First()
}

// Nav scopes a locator to navigation landmarks (<nav> or [role="navigation"]).
func (p *Page) Nav() *Locator {
	return p.Locator(`nav, [role="navigation"]`)
}

// Dialog scopes a locator to open dialogs (dialog[open], [role="dialog"], [role="alertdialog"]).
func (p *Page) Dialog() *Locator {
	return p.Locator(`dialog[open], [role="dialog"], [role="alertdialog"]`)
}

func (p *Page) newLocator(step locatorStep) *Locator {
	return &Locator{
		page:    p,
		steps:   []locatorStep{step},
		nth:     -1,
		timeout: p.timeout,
	}
}

func (l *Locator) clone() *Locator {
	cp := make([]locatorStep, len(l.steps))
	copy(cp, l.steps)
	return &Locator{
		page:    l.page,
		steps:   cp,
		nth:     l.nth,
		timeout: l.timeout,
	}
}

// Locator narrows this locator using a nested CSS selector.
func (l *Locator) Locator(css string) *Locator {
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "css", Val: css})
	n.nth = -1
	return n
}

// ByRole narrows this locator to descendants matching ARIA role and optional name.
func (l *Locator) ByRole(role string, name ...string) *Locator {
	nm := ""
	if len(name) > 0 {
		nm = name[0]
	}
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "role", Val: role, Name: nm})
	n.nth = -1
	return n
}

// ByLabel narrows this locator to form controls matching label.
func (l *Locator) ByLabel(label string) *Locator {
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "label", Val: label})
	n.nth = -1
	return n
}

// ByText narrows this locator to descendants containing text.
func (l *Locator) ByText(text string) *Locator {
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "text", Val: text})
	n.nth = -1
	return n
}

// ByPlaceholder narrows this locator to inputs matching placeholder.
func (l *Locator) ByPlaceholder(text string) *Locator {
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "placeholder", Val: text})
	n.nth = -1
	return n
}

// ByTestID narrows this locator to descendants matching data-testid.
func (l *Locator) ByTestID(id string) *Locator {
	n := l.clone()
	n.steps = append(n.steps, locatorStep{Kind: "testid", Val: id})
	n.nth = -1
	return n
}

// First selects the first matched element, opting out of strict single-match mode.
func (l *Locator) First() *Locator {
	n := l.clone()
	n.nth = 0
	return n
}

// Nth selects the 0-based i-th matched element, opting out of strict single-match mode.
func (l *Locator) Nth(i int) *Locator {
	n := l.clone()
	n.nth = i
	return n
}

// WithTimeout overrides the auto-waiting timeout for this locator.
func (l *Locator) WithTimeout(d time.Duration) *Locator {
	n := l.clone()
	if d > 0 {
		n.timeout = d
	}
	return n
}

// String returns a human-readable description of this locator.
func (l *Locator) String() string {
	parts := make([]string, len(l.steps))
	for i, s := range l.steps {
		if s.Name != "" {
			parts[i] = fmt.Sprintf("%s(%q, %q)", s.Kind, s.Val, s.Name)
		} else {
			parts[i] = fmt.Sprintf("%s(%q)", s.Kind, s.Val)
		}
	}
	desc := strings.Join(parts, " >> ")
	if l.nth == 0 {
		desc += ".First()"
	} else if l.nth > 0 {
		desc += fmt.Sprintf(".Nth(%d)", l.nth)
	}
	return desc
}

type locatorProbe struct {
	Count        int                 `json:"count"`
	Found        bool                `json:"found"`
	Visible      bool                `json:"visible"`
	Text         string              `json:"text"`
	Tag          string              `json:"tag"`
	X            float64             `json:"x"`
	Y            float64             `json:"y"`
	BX           float64             `json:"bx,omitempty"`
	BY           float64             `json:"by,omitempty"`
	BW           float64             `json:"bw,omitempty"`
	BH           float64             `json:"bh,omitempty"`
	Style        string              `json:"style,omitempty"`
	Scrolled     bool                `json:"scrolled,omitempty"`
	InputTyp     string              `json:"input_type,omitempty"`
	Options      []selectOptionProbe `json:"options,omitempty"`
	TargetIndex  int                 `json:"target_index,omitempty"`
	MatchedValue string              `json:"matched_value,omitempty"`
	Dark         bool                `json:"dark,omitempty"`
	FontSize     float64             `json:"font_size,omitempty"`
	Error        string              `json:"error,omitempty"`
}

func (p locatorProbe) rect() video.Rect {
	return video.Rect{X: p.BX, Y: p.BY, W: p.BW, H: p.BH}
}

func (l *Locator) queryJS(action string, arg string) string {
	stepsJSON, _ := json.Marshal(l.steps)
	actionJSON, _ := json.Marshal(action)
	argJSON, _ := json.Marshal(arg)
	return fmt.Sprintf(locatorRuntimeJS, string(stepsJSON), l.nth, string(actionJSON), string(argJSON))
}

func (l *Locator) evalProbe(ctx context.Context, action, arg string) (locatorProbe, error) {
	var res locatorProbe
	if err := l.page.browser.Evaluate(ctx, l.queryJS(action, arg), &res); err != nil {
		return locatorProbe{}, err
	}
	return res, nil
}

func (l *Locator) waitStrictMatch(requireVisible bool, action, arg string) (locatorProbe, error) {
	timeout := l.timeout
	if timeout <= 0 {
		timeout = defaultLocatorTimeout
	}
	deadline := time.Now().Add(timeout)
	var last locatorProbe
	var lastErr error
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, timeout))
		res, err := l.evalProbe(ctx, action, arg)
		cancel()
		if err != nil {
			lastErr = err
		} else {
			last = res
			if res.Count > 1 && l.nth < 0 {
				return res, fmt.Errorf("e2e: strict mode violation: locator %s resolved to %d elements; narrow the locator or call .First()/.Nth(i)", l.String(), res.Count)
			}
			if res.Found && (!requireVisible || res.Visible) {
				if res.Error != "" {
					return res, fmt.Errorf("e2e: %s on %s: %s", action, l.String(), res.Error)
				}
				return res, nil
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if lastErr != nil && last.Count == 0 {
		return last, fmt.Errorf("e2e: locator %s timed out after %v: %w", l.String(), timeout, lastErr)
	}
	if last.Count == 0 {
		return last, fmt.Errorf("e2e: locator %s matched 0 elements after %v", l.String(), timeout)
	}
	if requireVisible && !last.Visible {
		return last, fmt.Errorf("e2e: locator %s matched element (%s) but it was not visible after %v", l.String(), last.Tag, timeout)
	}
	return last, fmt.Errorf("e2e: locator %s timed out after %v", l.String(), timeout)
}

// Hover waits for a unique visible element and moves the pointer over its
// center (with curved Bezier glide and subtle target highlight when recording).
func (l *Locator) Hover() error {
	if !l.page.isRecording() {
		probe, err := l.waitStrictMatch(true, "prepare_click", "")
		if err != nil {
			return err
		}
		if probe.X > 0 || probe.Y > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
			defer cancel()
			if err := l.page.hoverAtPoint(ctx, probe.X, probe.Y, probe.rect(), video.PointerStyle(probe.Style)); err != nil {
				return fmt.Errorf("e2e: hover %s: %w", l.String(), err)
			}
		}
		return nil
	}

	probe, err := l.waitStrictMatch(true, "prepare_click_smooth", "")
	if err != nil {
		return err
	}
	pacing := l.page.activePacing()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, l.timeout+pacing.MaxMove+pacing.ScrollSettle+pacing.HoverDelay+l.page.slowMoDelay()))
	defer cancel()

	if probe.Scrolled && pacing.ScrollSettle > 0 {
		sleepCtx(ctx, pacing.ScrollSettle)
		if updated, rErr := l.evalProbe(ctx, "measure_rect", ""); rErr == nil && updated.Found {
			if updated.Style == "" {
				updated.Style = probe.Style
			}
			probe = updated
		}
	}

	if probe.X > 0 || probe.Y > 0 {
		if err := l.page.hoverAtPoint(ctx, probe.X, probe.Y, probe.rect(), video.PointerStyle(probe.Style)); err != nil {
			return fmt.Errorf("e2e: hover %s: %w", l.String(), err)
		}
	}
	return nil
}

// Click waits for a unique visible element and dispatches a real click at its center.
func (l *Locator) Click() error {
	if !l.page.isRecording() {
		probe, err := l.waitStrictMatch(true, "prepare_click", "")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
		defer cancel()
		if probe.X > 0 || probe.Y > 0 {
			if err := l.page.browser.ClickAt(ctx, probe.X, probe.Y); err != nil {
				return fmt.Errorf("e2e: click %s: %w", l.String(), err)
			}
		} else {
			// Fallback for fake drivers that don't compute layout bounding boxes.
			if _, err := l.evalProbe(ctx, "dom_click", ""); err != nil {
				return fmt.Errorf("e2e: click %s: %w", l.String(), err)
			}
		}
		// Let microtasks / navigation start settle briefly.
		time.Sleep(30 * time.Millisecond)
		return nil
	}

	probe, err := l.waitStrictMatch(true, "prepare_click_smooth", "")
	if err != nil {
		return err
	}
	pacing := l.page.activePacing()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, l.timeout+pacing.MaxMove+pacing.ScrollSettle+pacing.PostClickDelay+l.page.slowMoDelay()))
	defer cancel()

	if probe.Scrolled && pacing.ScrollSettle > 0 {
		sleepCtx(ctx, pacing.ScrollSettle)
		if updated, rErr := l.evalProbe(ctx, "measure_rect", ""); rErr == nil && updated.Found {
			if updated.Style == "" {
				updated.Style = probe.Style
			}
			probe = updated
		}
	}

	if probe.X > 0 || probe.Y > 0 {
		if err := l.page.clickAtPoint(ctx, probe.X, probe.Y, probe.rect(), video.PointerStyle(probe.Style)); err != nil {
			return fmt.Errorf("e2e: click %s: %w", l.String(), err)
		}
	} else {
		if _, err := l.evalProbe(ctx, "dom_click", ""); err != nil {
			return fmt.Errorf("e2e: click %s: %w", l.String(), err)
		}
	}
	time.Sleep(30 * time.Millisecond)
	return nil
}

// Fill waits for a unique visible input/textarea, clears it, and enters value.
func (l *Locator) Fill(value string) error {
	if !l.page.isRecording() {
		if _, err := l.waitStrictMatch(true, "fill", value); err != nil {
			return err
		}
		return nil
	}

	probe, err := l.waitStrictMatch(true, "prepare_fill", "smooth")
	if err != nil {
		return err
	}
	pacing := l.page.activePacing()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, l.timeout+pacing.MaxMove+pacing.MaxFieldType+pacing.ScrollSettle+pacing.PostTypeDelay+l.page.slowMoDelay()))
	defer cancel()

	if probe.Scrolled && pacing.ScrollSettle > 0 {
		sleepCtx(ctx, pacing.ScrollSettle)
		if updated, rErr := l.evalProbe(ctx, "measure_rect", ""); rErr == nil && updated.Found {
			probe.X, probe.Y = updated.X, updated.Y
			probe.BX, probe.BY, probe.BW, probe.BH = updated.BX, updated.BY, updated.BW, updated.BH
			if updated.Style != "" {
				probe.Style = updated.Style
			}
		}
	}

	if probe.X > 0 || probe.Y > 0 {
		if err := l.page.focusAtPoint(ctx, probe.X, probe.Y, probe.rect(), normalizePointerStyle(video.PointerStyle(probe.Style), video.PointerText)); err != nil {
			return fmt.Errorf("e2e: focus %s: %w", l.String(), err)
		}
	}

	if pacing.TypeCharDelay > 0 && (probe.X > 0 || probe.Y > 0) && !isStructuredInputType(probe.InputTyp) {
		if _, err := l.evalProbe(ctx, "clear_focus", ""); err != nil {
			return fmt.Errorf("e2e: clear %s: %w", l.String(), err)
		}
		typed, typeErr := l.page.typeTextProgressive(ctx, value, isTextualInputType(probe.InputTyp), func(partial string) error {
			_, err := l.evalProbe(ctx, "set_value_input", partial)
			return err
		})
		if typeErr != nil {
			return fmt.Errorf("e2e: fill %s: %w", l.String(), typeErr)
		}
		if typed {
			if _, err := l.evalProbe(ctx, "finalize_fill", value); err != nil {
				return fmt.Errorf("e2e: finalize fill %s: %w", l.String(), err)
			}
		}
	} else {
		if _, err := l.evalProbe(ctx, "fill", value); err != nil {
			return fmt.Errorf("e2e: fill %s: %w", l.String(), err)
		}
	}

	if dwell := pacing.PostTypeDelay + l.page.slowMoDelay(); dwell > 0 {
		sleepCtx(ctx, dwell)
	}
	return nil
}

// SelectOption waits for a unique visible <select> and selects by value or label.
func (l *Locator) SelectOption(value string) error {
	if !l.page.isRecording() {
		if _, err := l.waitStrictMatch(true, "select", value); err != nil {
			return err
		}
		return nil
	}

	probe, err := l.waitStrictMatch(true, "prepare_select", value)
	if err != nil {
		return err
	}
	pacing := l.page.activePacing()
	totalBudget := pacing.MaxMove*2 + pacing.ScrollSettle + pacing.HoverDelay +
		pacing.DropdownOpenDelay + pacing.DropdownHoverDelay + pacing.PressDuration*2 +
		pacing.PostTypeDelay + l.page.slowMoDelay()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, l.timeout+totalBudget))
	defer cancel()

	if probe.Scrolled && pacing.ScrollSettle > 0 {
		sleepCtx(ctx, pacing.ScrollSettle)
		if updated, rErr := l.evalProbe(ctx, "measure_rect", ""); rErr == nil && updated.Found {
			probe.X, probe.Y = updated.X, updated.Y
			probe.BX, probe.BY, probe.BW, probe.BH = updated.BX, updated.BY, updated.BW, updated.BH
		}
	}

	matchedVal := probe.MatchedValue
	if len(probe.Options) == 0 {
		matchedVal = value
	}
	info := selectDropdownInfo{
		Box:          probe.rect(),
		CenterX:      probe.X,
		CenterY:      probe.Y,
		Options:      toVideoDropdownOptions(probe.Options),
		TargetIndex:  probe.TargetIndex,
		MatchedValue: matchedVal,
		Dark:         probe.Dark,
		FontSize:     probe.FontSize,
	}
	return l.page.selectDropdown(
		ctx,
		info,
		func() error {
			_, err := l.evalProbe(ctx, "focus_el", "")
			return err
		},
		func(val string) error {
			res, err := l.evalProbe(ctx, "select", val)
			if err != nil {
				return err
			}
			if res.Error != "" {
				return fmt.Errorf("e2e: select on %s: %s", l.String(), res.Error)
			}
			return nil
		},
	)
}

// Submit submits the element's form via requestSubmit().
func (l *Locator) Submit() error {
	if !l.page.isRecording() {
		if _, err := l.waitStrictMatch(false, "submit", ""); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		return nil
	}

	pacing := l.page.activePacing()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, l.timeout+pacing.MaxMove+pacing.ScrollSettle+pacing.HoverDelay+pacing.PressDuration+pacing.PostClickDelay+l.page.slowMoDelay()))
	defer cancel()
	if probe, err := l.waitStrictMatch(false, "prepare_submit", ""); err == nil && (probe.X > 0 || probe.Y > 0) {
		if probe.Scrolled && pacing.ScrollSettle > 0 {
			sleepCtx(ctx, pacing.ScrollSettle)
			if updated, rErr := l.evalProbe(ctx, "prepare_submit", "nosmooth"); rErr == nil && updated.Found {
				if updated.Style == "" {
					updated.Style = probe.Style
				}
				probe = updated
			}
		}
		_ = l.page.glideTo(ctx, probe.X, probe.Y, normalizePointerStyle(video.PointerStyle(probe.Style), video.PointerHand))
		if pacing.HoverDelay > 0 {
			sleepCtx(ctx, pacing.HoverDelay)
		}
		pressAt := time.Now()
		releaseAt := pressAt.Add(max(75*time.Millisecond, pacing.PressDuration))
		if rec := l.page.getRecorder(); rec != nil {
			if probe.BW > 0 && probe.BH > 0 {
				rec.RecordHighlight(pressAt, pressAt.Add(380*time.Millisecond), probe.rect())
			}
			rec.RecordClick(pressAt, releaseAt, probe.X, probe.Y)
		}
		if pacing.PressDuration > 0 {
			sleepCtx(ctx, pacing.PressDuration)
		}
	}
	if _, err := l.waitStrictMatch(false, "submit", ""); err != nil {
		return err
	}
	time.Sleep(40 * time.Millisecond)
	if dwell := pacing.PostClickDelay + l.page.slowMoDelay(); dwell > 0 {
		sleepCtx(ctx, dwell)
	}
	return nil
}

// Text waits for a unique element and returns its normalized text content.
func (l *Locator) Text() (string, error) {
	probe, err := l.waitStrictMatch(false, "probe", "")
	if err != nil {
		return "", err
	}
	return probe.Text, nil
}

// Count returns the current number of matching elements immediately.
func (l *Locator) Count() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
	defer cancel()
	probe, err := l.evalProbe(ctx, "probe", "")
	if err != nil {
		return 0, err
	}
	return probe.Count, nil
}

// ExpectVisible waits until a unique element matching this locator is visible.
func (l *Locator) ExpectVisible() error {
	_, err := l.waitStrictMatch(true, "probe", "")
	return err
}

// ExpectHidden waits until no matching element is visible (either absent or hidden).
func (l *Locator) ExpectHidden() error {
	timeout := l.timeout
	if timeout <= 0 {
		timeout = defaultLocatorTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, timeout))
		probe, err := l.evalProbe(ctx, "probe", "")
		cancel()
		if err == nil && (!probe.Found || !probe.Visible) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: expected locator %s to be hidden, but it remained visible after %v", l.String(), timeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ExpectText waits until a unique element's text contains sub.
func (l *Locator) ExpectText(sub string) error {
	timeout := l.timeout
	if timeout <= 0 {
		timeout = defaultLocatorTimeout
	}
	deadline := time.Now().Add(timeout)
	var lastText string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, timeout))
		probe, err := l.evalProbe(ctx, "probe", "")
		cancel()
		if err == nil {
			if probe.Count > 1 && l.nth < 0 {
				return fmt.Errorf("e2e: strict mode violation: locator %s resolved to %d elements; narrow the locator or call .First()/.Nth(i)", l.String(), probe.Count)
			}
			if probe.Found {
				lastText = probe.Text
				if strings.Contains(probe.Text, sub) {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: expected locator %s to contain text %q, last seen %q after %v", l.String(), sub, lastText, timeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ExpectCount waits until the locator resolves to exactly n elements.
func (l *Locator) ExpectCount(n int) error {
	timeout := l.timeout
	if timeout <= 0 {
		timeout = defaultLocatorTimeout
	}
	deadline := time.Now().Add(timeout)
	lastCount := -1
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, timeout))
		probe, err := l.evalProbe(ctx, "probe", "")
		cancel()
		if err == nil {
			lastCount = probe.Count
			if probe.Count == n {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: expected locator %s count %d, got %d after %v", l.String(), n, lastCount, timeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// locatorRuntimeJS resolves chained semantic locators, enforces strict mode,
// checks true visibility (including closed <details> containers), and executes
// DOM mutations cleanly inside the browser context.
const locatorRuntimeJS = `(() => {
  const steps = %s;
  const nth = %d;
  const action = %s;
  const arg = %s;

  const norm = s => (s || '').replace(/\s+/g, ' ').trim();

  const isVisible = el => {
    if (!el || !el.isConnected) return false;
    if (el.hidden) return false;
    // Check closed <details> ancestor (summary itself stays visible).
    let cur = el.parentElement;
    while (cur) {
      if (cur.tagName === 'DETAILS' && !cur.open) {
        const directSummary = cur.querySelector(':scope > summary');
        if (!directSummary || (el !== directSummary && !directSummary.contains(el))) {
          return false;
        }
      }
      cur = cur.parentElement;
    }
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') {
      return false;
    }
    const rect = el.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0;
  };

  const accessibleName = el => {
    if (!el) return '';
    const ariaLabel = el.getAttribute('aria-label');
    if (ariaLabel) return norm(ariaLabel);
    const labelledBy = el.getAttribute('aria-labelledby');
    if (labelledBy) {
      const txt = labelledBy.split(/\s+/).map(id => {
        const ref = document.getElementById(id);
        return ref ? norm(ref.textContent) : '';
      }).filter(Boolean).join(' ');
      if (txt) return txt;
    }
    if (el.id) {
      const lbl = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
      if (lbl) return norm(lbl.textContent);
    }
    const parentLabel = el.closest('label');
    if (parentLabel && el !== parentLabel) return norm(parentLabel.textContent);
    if (el.tagName === 'INPUT' && ['button', 'submit', 'reset'].includes((el.type || '').toLowerCase())) {
      if (el.value) return norm(el.value);
    }
    const alt = el.getAttribute('alt');
    if (alt) return norm(alt);
    const title = el.getAttribute('title');
    const txt = norm(el.innerText || el.textContent);
    return txt || norm(title);
  };

  const roleSelector = role => {
    const r = (role || '').toLowerCase();
    switch (r) {
      case 'button': return 'button, input[type="button"], input[type="submit"], input[type="reset"], summary, [role="button"]';
      case 'link': return 'a[href], [role="link"]';
      case 'heading': return 'h1, h2, h3, h4, h5, h6, [role="heading"]';
      case 'textbox': return 'input:not([type="hidden"]):not([type="checkbox"]):not([type="radio"]):not([type="submit"]):not([type="button"]):not([type="reset"]), textarea, [role="textbox"]';
      case 'combobox': return 'select, [role="combobox"]';
      case 'checkbox': return 'input[type="checkbox"], [role="checkbox"]';
      case 'radio': return 'input[type="radio"], [role="radio"]';
      case 'navigation': return 'nav, [role="navigation"]';
      case 'banner': return 'header, [role="banner"]';
      case 'main': return 'main, [role="main"]';
      case 'dialog': return 'dialog[open], [role="dialog"]';
      case 'alertdialog': return '[role="alertdialog"]';
      case 'alert': return '[role="alert"]';
      case 'status': return '[role="status"]';
      case 'tab': return '[role="tab"]';
      case 'row': return 'tr, [role="row"]';
      case 'listitem': return 'li, [role="listitem"]';
      default: return '[role="' + CSS.escape(r) + '"]';
    }
  };

  const uniq = arr => Array.from(new Set(arr));

  const queryStep = (roots, step) => {
    const out = [];
    for (const root of roots) {
      if (!root || !root.querySelectorAll) continue;
      if (step.kind === 'css') {
        out.push(...root.querySelectorAll(step.val));
      } else if (step.kind === 'testid') {
        out.push(...root.querySelectorAll('[data-testid="' + CSS.escape(step.val) + '"]'));
      } else if (step.kind === 'placeholder') {
        const needle = norm(step.val).toLowerCase();
        for (const el of root.querySelectorAll('input[placeholder], textarea[placeholder]')) {
          if (norm(el.getAttribute('placeholder')).toLowerCase().includes(needle)) {
            out.push(el);
          }
        }
      } else if (step.kind === 'label') {
        const needle = norm(step.val).toLowerCase();
        for (const lbl of root.querySelectorAll('label')) {
          if (!norm(lbl.textContent).toLowerCase().includes(needle)) continue;
          const forId = lbl.getAttribute('for');
          if (forId) {
            const ctrl = document.getElementById(forId);
            if (ctrl) out.push(ctrl);
          } else {
            const ctrl = lbl.querySelector('input, select, textarea');
            if (ctrl) out.push(ctrl);
          }
        }
        for (const el of root.querySelectorAll('input[aria-label], select[aria-label], textarea[aria-label]')) {
          if (norm(el.getAttribute('aria-label')).toLowerCase().includes(needle)) {
            out.push(el);
          }
        }
      } else if (step.kind === 'role') {
        const sel = roleSelector(step.val);
        const want = norm(step.name).toLowerCase();
        for (const el of root.querySelectorAll(sel)) {
          if (!want || accessibleName(el).toLowerCase().includes(want)) {
            out.push(el);
          }
        }
      } else if (step.kind === 'text') {
        const needle = norm(step.val).toLowerCase();
        const candidates = Array.from(root.querySelectorAll('*')).filter(el => {
          if (el.tagName === 'SCRIPT' || el.tagName === 'STYLE') return false;
          const txt = norm(el.innerText || el.textContent).toLowerCase();
          if (!txt.includes(needle)) return false;
          // Prefer deepest elements containing the text.
          for (const ch of el.children) {
            if (norm(ch.innerText || ch.textContent).toLowerCase().includes(needle)) {
              return false;
            }
          }
          return true;
        });
        out.push(...candidates);
      }
    }
    return uniq(out);
  };

  let matches = [document];
  for (const step of steps) {
    matches = queryStep(matches, step);
    if (matches.length === 0) break;
  }

  const count = matches.length;
  let el = null;
  if (nth >= 0) {
    if (nth < count) el = matches[nth];
  } else if (count === 1) {
    el = matches[0];
  }

  if (!el) {
    return { count, found: false, visible: false, text: '', tag: '', x: 0, y: 0 };
  }

  const vis = isVisible(el);
  const text = norm(el.innerText || el.textContent || el.value || '');
  const tag = (el.tagName || '').toLowerCase();

  const inferPointerStyle = target => {
    if (!target) return 'arrow';
    const t = (target.tagName || '').toLowerCase();
    const role = (target.getAttribute('role') || '').toLowerCase();
    if (t === 'textarea' || target.isContentEditable || role === 'textbox') return 'text';
    if (t === 'input') {
      const tp = (target.type || 'text').toLowerCase();
      if (['checkbox', 'radio', 'submit', 'button', 'reset', 'file'].includes(tp)) return 'pointer';
      return 'text';
    }
    if (t === 'button' || t === 'select' || t === 'summary' || t === 'label' || (t === 'a' && target.hasAttribute('href'))) {
      return 'pointer';
    }
    if (['button', 'link', 'tab', 'checkbox', 'radio', 'menuitem', 'combobox', 'option'].includes(role)) {
      return 'pointer';
    }
    const cs = window.getComputedStyle(target);
    if (cs && cs.cursor === 'pointer') return 'pointer';
    if (cs && cs.cursor === 'text') return 'text';
    if (target.closest && target.closest('a[href], button, summary, label, [role="button"], [role="link"], [role="tab"]')) {
      return 'pointer';
    }
    return 'arrow';
  };

  const inViewport = rect => (
    rect.top >= 4 &&
    rect.left >= 4 &&
    rect.bottom <= (window.innerHeight || document.documentElement.clientHeight) - 4 &&
    rect.right <= (window.innerWidth || document.documentElement.clientWidth) - 4
  );

  const packRect = (target, scrolled, inputType) => {
    const rect = target.getBoundingClientRect();
    return {
      count,
      found: true,
      visible: true,
      text,
      tag,
      x: rect.left + rect.width / 2,
      y: rect.top + rect.height / 2,
      bx: rect.left,
      by: rect.top,
      bw: rect.width,
      bh: rect.height,
      style: inferPointerStyle(target),
      scrolled: !!scrolled,
      input_type: inputType || ''
    };
  };

  const setNativeValue = (target, val) => {
    if (target.matches('input, textarea')) {
      const proto = target.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
      if (setter) setter.call(target, val);
      else target.value = val;
    } else {
      target.textContent = val;
    }
  };

  if (action === 'probe') {
    return { count, found: true, visible: vis, text, tag, x: 0, y: 0 };
  }
  if (!vis && action !== 'submit' && action !== 'prepare_submit') {
    return { count, found: true, visible: false, text, tag, x: 0, y: 0 };
  }

  if (action === 'measure_rect') {
    return packRect(el, false, '');
  }
  if (action === 'prepare_click') {
    el.scrollIntoView({ block: 'center', inline: 'center' });
    return packRect(el, false, '');
  }
  if (action === 'prepare_click_smooth') {
    const r0 = el.getBoundingClientRect();
    let scrolled = false;
    if (!inViewport(r0)) {
      el.scrollIntoView({ behavior: 'smooth', block: 'center', inline: 'center' });
      scrolled = true;
    }
    return packRect(el, scrolled, '');
  }
  if (action === 'dom_click') {
    el.click();
    return { count, found: true, visible: true, text, tag, x: 0, y: 0 };
  }
  if (action === 'prepare_fill') {
    if (!el.matches('input, textarea, [contenteditable="true"]')) {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'element is not fillable (' + tag + ')' };
    }
    const r0 = el.getBoundingClientRect();
    let scrolled = false;
    if (!inViewport(r0)) {
      el.scrollIntoView({ behavior: arg === 'smooth' ? 'smooth' : 'auto', block: 'center', inline: 'center' });
      scrolled = true;
    }
    const inputType = tag === 'textarea' ? 'textarea' : (el.isContentEditable ? 'contenteditable' : (el.type || 'text').toLowerCase());
    return packRect(el, scrolled, inputType);
  }
  if (action === 'clear_focus') {
    el.focus();
    setNativeValue(el, '');
    el.dispatchEvent(new Event('input', { bubbles: true }));
    return { count, found: true, visible: true, text: '', tag, x: 0, y: 0 };
  }
  if (action === 'set_value_input') {
    el.focus();
    setNativeValue(el, arg);
    el.dispatchEvent(new Event('input', { bubbles: true }));
    return { count, found: true, visible: true, text: arg, tag, x: 0, y: 0 };
  }
  if (action === 'finalize_fill') {
    const curVal = el.matches('input, textarea') ? el.value : (el.textContent || '');
    if (curVal !== arg) {
      setNativeValue(el, arg);
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { count, found: true, visible: true, text: arg, tag, x: 0, y: 0 };
  }
  if (action === 'fill') {
    if (!el.matches('input, textarea, [contenteditable="true"]')) {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'element is not fillable (' + tag + ')' };
    }
    el.scrollIntoView({ block: 'center', inline: 'center' });
    el.focus();
    setNativeValue(el, arg);
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { count, found: true, visible: true, text: arg, tag, x: 0, y: 0 };
  }
  const isDarkBg = target => {
    const parseColor = str => {
      if (!str) return null;
      const m = str.match(/rgba?\(\s*([\d.]+)[\s,]+([\d.]+)[\s,]+([\d.]+)(?:\s*[,/]\s*([\d.]+))?\s*\)/i);
      if (m) {
        const a = m[4] === undefined ? 1 : parseFloat(m[4]);
        return { r: parseFloat(m[1]), g: parseFloat(m[2]), b: parseFloat(m[3]), a };
      }
      const ms = str.match(/color\(srgb\s+([\d.]+)\s+([\d.]+)\s+([\d.]+)(?:\s*\/\s*([\d.]+))?\s*\)/i);
      if (ms) {
        const a = ms[4] === undefined ? 1 : parseFloat(ms[4]);
        return { r: parseFloat(ms[1]) * 255, g: parseFloat(ms[2]) * 255, b: parseFloat(ms[3]) * 255, a };
      }
      return null;
    };
    let cur = target;
    while (cur) {
      const cs = window.getComputedStyle(cur);
      if (cs) {
        const c = parseColor(cs.backgroundColor);
        if (c && c.a > 0.15) {
          const lum = (0.2126 * c.r + 0.7152 * c.g + 0.0722 * c.b) / 255;
          return lum < 0.45;
        }
      }
      cur = cur.parentElement;
    }
    return false;
  };

  if (action === 'focus_el') {
    el.focus();
    return { count, found: true, visible: true, text, tag, x: 0, y: 0 };
  }
  if (action === 'prepare_select') {
    if (el.tagName !== 'SELECT') {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'element is not a <select> (' + tag + ')' };
    }
    const r0 = el.getBoundingClientRect();
    let scrolled = false;
    if (!inViewport(r0)) {
      el.scrollIntoView({ behavior: 'smooth', block: 'center', inline: 'center' });
      scrolled = true;
    }
    const opts = Array.from(el.options).map(opt => ({
      label: norm(opt.textContent || opt.label || opt.value),
      value: opt.value,
      selected: !!opt.selected,
      disabled: !!opt.disabled
    }));
    let targetIndex = -1;
    let matchedValue = '';
    for (let i = 0; i < el.options.length; i++) {
      const opt = el.options[i];
      if (opt.value === arg || norm(opt.textContent) === norm(arg)) {
        targetIndex = i;
        matchedValue = opt.value;
        break;
      }
    }
    if (targetIndex < 0) {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'option not found: ' + arg };
    }
    const packed = packRect(el, scrolled, 'select');
    packed.options = opts;
    packed.target_index = targetIndex;
    packed.matched_value = matchedValue;
    packed.dark = isDarkBg(el);
    packed.font_size = parseFloat(window.getComputedStyle(el).fontSize) || 14;
    return packed;
  }
  if (action === 'select') {
    if (el.tagName !== 'SELECT') {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'element is not a <select> (' + tag + ')' };
    }
    let matched = false;
    for (const opt of Array.from(el.options)) {
      if (opt.value === arg || norm(opt.textContent) === norm(arg)) {
        el.value = opt.value;
        matched = true;
        break;
      }
    }
    if (!matched) {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'option not found: ' + arg };
    }
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { count, found: true, visible: true, text: el.value, tag, x: 0, y: 0 };
  }
  if (action === 'prepare_submit') {
    const form = el.tagName === 'FORM' ? el : el.closest('form');
    if (!form) {
      return { count, found: true, visible: vis, text, tag, x: 0, y: 0, error: 'no enclosing <form> found' };
    }
    const btn = form.querySelector('button[type="submit"], input[type="submit"], button:not([type])');
    const target = (btn && isVisible(btn)) ? btn : (vis ? el : null);
    if (!target) {
      return { count, found: true, visible: vis, text, tag, x: 0, y: 0 };
    }
    const r0 = target.getBoundingClientRect();
    let scrolled = false;
    if (arg !== 'nosmooth' && !inViewport(r0)) {
      target.scrollIntoView({ behavior: 'smooth', block: 'center', inline: 'center' });
      scrolled = true;
    }
    return packRect(target, scrolled, '');
  }
  if (action === 'submit') {
    const form = el.tagName === 'FORM' ? el : el.closest('form');
    if (!form) {
      return { count, found: true, visible: vis, text, tag, x: 0, y: 0, error: 'no enclosing <form> found' };
    }
    if (typeof form.requestSubmit === 'function') {
      form.requestSubmit();
    } else {
      form.submit();
    }
    return { count, found: true, visible: vis, text, tag, x: 0, y: 0 };
  }
  return { count, found: true, visible: vis, text, tag, x: 0, y: 0 };
})()`
