package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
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
	Count   int     `json:"count"`
	Found   bool    `json:"found"`
	Visible bool    `json:"visible"`
	Text    string  `json:"text"`
	Tag     string  `json:"tag"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Error   string  `json:"error,omitempty"`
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

// Click waits for a unique visible element and dispatches a real click at its center.
func (l *Locator) Click() error {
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

// Fill waits for a unique visible input/textarea, clears it, and enters value.
func (l *Locator) Fill(value string) error {
	if _, err := l.waitStrictMatch(true, "fill", value); err != nil {
		return err
	}
	return nil
}

// SelectOption waits for a unique visible <select> and selects by value or label.
func (l *Locator) SelectOption(value string) error {
	if _, err := l.waitStrictMatch(true, "select", value); err != nil {
		return err
	}
	return nil
}

// Submit submits the element's form via requestSubmit().
func (l *Locator) Submit() error {
	if _, err := l.waitStrictMatch(false, "submit", ""); err != nil {
		return err
	}
	time.Sleep(40 * time.Millisecond)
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

  if (action === 'probe') {
    return { count, found: true, visible: vis, text, tag, x: 0, y: 0 };
  }
  if (!vis && action !== 'submit') {
    return { count, found: true, visible: false, text, tag, x: 0, y: 0 };
  }

  if (action === 'prepare_click') {
    el.scrollIntoView({ block: 'center', inline: 'center' });
    const rect = el.getBoundingClientRect();
    return { count, found: true, visible: true, text, tag, x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
  }
  if (action === 'dom_click') {
    el.click();
    return { count, found: true, visible: true, text, tag, x: 0, y: 0 };
  }
  if (action === 'fill') {
    if (!el.matches('input, textarea, [contenteditable="true"]')) {
      return { count, found: true, visible: true, text, tag, x: 0, y: 0, error: 'element is not fillable (' + tag + ')' };
    }
    el.scrollIntoView({ block: 'center', inline: 'center' });
    el.focus();
    if (el.matches('input, textarea')) {
      const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
      if (setter) setter.call(el, arg);
      else el.value = arg;
    } else {
      el.textContent = arg;
    }
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
    return { count, found: true, visible: true, text: arg, tag, x: 0, y: 0 };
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
