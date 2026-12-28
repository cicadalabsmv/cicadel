package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// UIKit provides high-level, accessible interaction drivers tailored to
// Cicadel's pkg/ui/kit component primitives (shells, mobile drawer nav,
// dialogs, tabs, tables, forms, and flash/alert banners).
type UIKit struct {
	page *Page
}

// ExpectHeading asserts a primary page heading matching text, scoped to
// header/banner/main h1 landmarks to avoid strict-mode collisions with brand
// logos or secondary section titles.
func (k *UIKit) ExpectHeading(text string) error {
	deadline := time.Now().Add(k.page.timeout)
	var lastSeen []string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, k.page.timeout))
		var headings []string
		err := k.page.browser.Evaluate(ctx, `(() => {
			const norm = s => (s || '').replace(/\s+/g, ' ').trim();
			const els = Array.from(document.querySelectorAll('main h1, [role="main"] h1, header h1, [role="banner"] h1, h1'));
			return Array.from(new Set(els)).map(e => norm(e.innerText || e.textContent)).filter(Boolean);
		})()`, &headings)
		cancel()
		if err == nil {
			lastSeen = headings
			for _, h := range headings {
				if strings.Contains(h, text) {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: ui/kit ExpectHeading(%q) not found; saw headings %q", text, lastSeen)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// NavClick clicks a navigation link matching label. On mobile viewports (or
// whenever the desktop sidebar/topbar nav is hidden), NavClick automatically
// opens pkg/ui/kit's mobile <details><summary aria-label="Toggle navigation">
// drawer before clicking the link.
func (k *UIKit) NavClick(label string) error {
	if err := k.clickVisibleNavLink(label); err == nil {
		return nil
	}

	// Open mobile navigation drawer if present and closed.
	ctx, cancel := context.WithTimeout(context.Background(), k.page.timeout)
	var toggled bool
	_ = k.page.browser.Evaluate(ctx, `(() => {
		const summary = document.querySelector('summary[aria-label="Toggle navigation"], header details > summary');
		if (summary) {
			const details = summary.closest('details');
			if (details && !details.open) {
				summary.click();
				return true;
			}
		}
		const btn = document.querySelector('button[aria-label*="Toggle navigation" i], button[aria-label*="menu" i], [data-mobile-nav-toggle]');
		if (btn) {
			btn.click();
			return true;
		}
		return false;
	})()`, &toggled)
	cancel()
	if toggled {
		time.Sleep(50 * time.Millisecond)
	}

	return k.clickVisibleNavLink(label)
}

func (k *UIKit) clickVisibleNavLink(label string) error {
	labelJSON, _ := json.Marshal(label)
	deadline := time.Now().Add(k.page.timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, k.page.timeout))
		var pos struct {
			Found bool    `json:"found"`
			X     float64 `json:"x"`
			Y     float64 `json:"y"`
		}
		err := k.page.browser.Evaluate(ctx, fmt.Sprintf(`(() => {
			const needle = (%s).replace(/\s+/g, ' ').trim().toLowerCase();
			const norm = s => (s || '').replace(/\s+/g, ' ').trim().toLowerCase();
			const isVis = el => {
				if (!el || !el.isConnected || el.hidden) return false;
				let cur = el.parentElement;
				while (cur) {
					if (cur.tagName === 'DETAILS' && !cur.open) return false;
					cur = cur.parentElement;
				}
				const st = window.getComputedStyle(el);
				if (!st || st.display === 'none' || st.visibility === 'hidden' || st.opacity === '0') return false;
				const r = el.getBoundingClientRect();
				return r.width > 0 && r.height > 0;
			};
			for (const a of document.querySelectorAll('nav a[href], [role="navigation"] a[href], aside a[href]')) {
				if (!isVis(a)) continue;
				if (norm(a.innerText || a.textContent).includes(needle)) {
					a.scrollIntoView({block: 'center', inline: 'center'});
					const r = a.getBoundingClientRect();
					return {found: true, x: r.left + r.width / 2, y: r.top + r.height / 2};
				}
			}
			return {found: false, x: 0, y: 0};
		})()`, string(labelJSON)), &pos)
		cancel()
		if err == nil && pos.Found {
			clickCtx, clickCancel := context.WithTimeout(context.Background(), k.page.timeout)
			clickErr := k.page.browser.ClickAt(clickCtx, pos.X, pos.Y)
			clickCancel()
			if clickErr != nil {
				return clickErr
			}
			time.Sleep(40 * time.Millisecond)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: ui/kit NavClick(%q): no visible navigation link matched", label)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ConfirmAction triggers an action button/link matching triggerLabel, waits
// for a confirmation dialog, and clicks the confirm button matching confirmLabel.
func (k *UIKit) ConfirmAction(triggerLabel, confirmLabel string) error {
	if err := k.page.ByRole("button", triggerLabel).First().Click(); err != nil {
		if linkErr := k.page.ByRole("link", triggerLabel).First().Click(); linkErr != nil {
			return fmt.Errorf("e2e: ui/kit ConfirmAction trigger %q: %w", triggerLabel, err)
		}
	}
	dlg := k.page.Dialog().First()
	if err := dlg.ExpectVisible(); err != nil {
		return fmt.Errorf("e2e: ui/kit ConfirmAction waiting for dialog: %w", err)
	}
	if err := dlg.ByRole("button", confirmLabel).First().Click(); err != nil {
		return fmt.Errorf("e2e: ui/kit ConfirmAction confirm %q: %w", confirmLabel, err)
	}
	return nil
}

// ExpectDialog asserts that a visible dialog containing title is open.
func (k *UIKit) ExpectDialog(title string) error {
	dlg := k.page.Dialog().First()
	if err := dlg.ExpectVisible(); err != nil {
		return err
	}
	if strings.TrimSpace(title) == "" {
		return nil
	}
	return dlg.ExpectText(title)
}

// ClickTab clicks a tab matching label (supporting both [role="tab"] and
// pkg/ui/kit tab navigation links).
func (k *UIKit) ClickTab(label string) error {
	if err := k.page.ByRole("tab", label).First().WithTimeout(500 * time.Millisecond).Click(); err == nil {
		return nil
	}
	return k.page.Nav().ByRole("link", label).First().Click()
}

// ExpectTableRow asserts that a visible table row contains containsText.
func (k *UIKit) ExpectTableRow(containsText string) error {
	deadline := time.Now().Add(k.page.timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, k.page.timeout))
		var matched bool
		err := k.page.browser.Evaluate(ctx, fmt.Sprintf(`(() => {
			const needle = (%s).toLowerCase();
			for (const row of document.querySelectorAll('tbody tr, [role="row"]')) {
				const txt = (row.innerText || row.textContent || '').replace(/\s+/g, ' ').trim().toLowerCase();
				if (txt.includes(needle)) return true;
			}
			return false;
		})()`, mustJSON(containsText)), &matched)
		cancel()
		if err == nil && matched {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: ui/kit ExpectTableRow(%q): no matching row found", containsText)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ExpectEmptyState asserts that a pkg/ui/kit empty-state block is rendered
// (or a table has zero body rows alongside an empty-state container).
func (k *UIKit) ExpectEmptyState() error {
	deadline := time.Now().Add(k.page.timeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, k.page.timeout))
		var found bool
		err := k.page.browser.Evaluate(ctx, `(() => {
			if (document.querySelector('[data-empty-state]')) return true;
			if (document.querySelector('.border-dashed')) return true;
			const tables = document.querySelectorAll('table');
			if (tables.length > 0 && document.querySelectorAll('tbody tr').length === 0) return true;
			return false;
		})()`, &found)
		cancel()
		if err == nil && found {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: ui/kit ExpectEmptyState: empty state not detected")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// FillForm populates form inputs/selects/textareas in deterministic key order,
// matching each key by label, placeholder, or HTML name attribute.
func (k *UIKit) FillForm(fields map[string]string) error {
	keys := make([]string, 0, len(fields))
	for name := range fields {
		keys = append(keys, name)
	}
	sort.Strings(keys)

	for _, key := range keys {
		val := fields[key]
		if err := k.fillField(key, val); err != nil {
			return err
		}
	}
	return nil
}

func (k *UIKit) fillField(key, val string) error {
	ctx, cancel := context.WithTimeout(context.Background(), k.page.timeout)
	defer cancel()
	var res struct {
		Found bool   `json:"found"`
		Error string `json:"error,omitempty"`
	}
	js := fmt.Sprintf(`(() => {
		const key = (%s).trim();
		const keyLower = key.toLowerCase();
		const val = %s;
		const norm = s => (s || '').replace(/\s+/g, ' ').trim();

		let el = document.querySelector('[name="' + CSS.escape(key) + '"]');
		if (!el) {
			for (const lbl of document.querySelectorAll('label')) {
				if (norm(lbl.textContent).toLowerCase().includes(keyLower)) {
					const forId = lbl.getAttribute('for');
					if (forId) el = document.getElementById(forId);
					else el = lbl.querySelector('input, select, textarea');
					if (el) break;
				}
			}
		}
		if (!el) {
			for (const inp of document.querySelectorAll('input[placeholder], textarea[placeholder]')) {
				if (norm(inp.getAttribute('placeholder')).toLowerCase().includes(keyLower)) {
					el = inp;
					break;
				}
			}
		}
		if (!el) return {found: false};
		el.scrollIntoView({block: 'center'});
		el.focus();
		if (el.tagName === 'SELECT') {
			let ok = false;
			for (const opt of Array.from(el.options)) {
				if (opt.value === val || norm(opt.textContent) === norm(val)) {
					el.value = opt.value;
					ok = true;
					break;
				}
			}
			if (!ok) return {found: true, error: 'option not found: ' + val};
		} else if (el.type === 'checkbox') {
			el.checked = (val === 'true' || val === '1' || val === 'on');
		} else {
			const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
			const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
			if (setter) setter.call(el, val);
			else el.value = val;
		}
		el.dispatchEvent(new Event('input', {bubbles: true}));
		el.dispatchEvent(new Event('change', {bubbles: true}));
		return {found: true};
	})()`, mustJSON(key), mustJSON(val))
	if err := k.page.browser.Evaluate(ctx, js, &res); err != nil {
		return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
	}
	if !res.Found {
		return fmt.Errorf("e2e: ui/kit FillForm: field %q not found by name, label, or placeholder", key)
	}
	if res.Error != "" {
		return fmt.Errorf("e2e: ui/kit FillForm(%q): %s", key, res.Error)
	}
	return nil
}

// SubmitForm submits the active form via buttonLabel (or the first submit button
// when buttonLabel is empty), waits for completion, verifies HTTP status < 400,
// and verifies Cache-Control contains "no-store" for authenticated roles.
func (k *UIKit) SubmitForm(buttonLabel string) error {
	if strings.TrimSpace(buttonLabel) != "" {
		if err := k.page.ByRole("button", buttonLabel).First().Click(); err != nil {
			return fmt.Errorf("e2e: ui/kit SubmitForm(%q): %w", buttonLabel, err)
		}
	} else {
		if err := k.page.Locator(`form button[type="submit"], form input[type="submit"]`).First().Click(); err != nil {
			return fmt.Errorf("e2e: ui/kit SubmitForm: %w", err)
		}
	}

	// Wait for page readyState complete after submission.
	deadline := time.Now().Add(k.page.timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		var ready bool
		err := k.page.browser.Evaluate(ctx, `document.readyState === 'complete'`, &ready)
		cancel()
		if err == nil && ready {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	status := k.page.Status()
	if status >= 400 {
		return fmt.Errorf("e2e: ui/kit SubmitForm resulted in HTTP status %d", status)
	}
	if !isAnonymousRole(k.page.role) && status > 0 {
		cc := strings.ToLower(k.page.ResponseHeaders().Get("Cache-Control"))
		if !strings.Contains(cc, "no-store") {
			return fmt.Errorf("e2e: ui/kit SubmitForm authenticated response missing Cache-Control: no-store (got %q)", k.page.ResponseHeaders().Get("Cache-Control"))
		}
	}
	return nil
}

// ExpectFlash asserts that a pkg/ui/kit flash banner ([role="status"],
// [role="alert"], [data-level], or [data-flash]) displays containsText.
func (k *UIKit) ExpectFlash(containsText string) error {
	return k.waitSelectorText(`[role="status"], [role="alert"], [data-level], [data-flash]`, containsText, "ExpectFlash")
}

// ExpectAlert asserts that an alert element ([role="alert"]) displays containsText.
func (k *UIKit) ExpectAlert(containsText string) error {
	return k.waitSelectorText(`[role="alert"]`, containsText, "ExpectAlert")
}

func (k *UIKit) waitSelectorText(selector, containsText, method string) error {
	deadline := time.Now().Add(k.page.timeout)
	var lastTexts []string
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, k.page.timeout))
		var texts []string
		err := k.page.browser.Evaluate(ctx, fmt.Sprintf(`(() => {
			const norm = s => (s || '').replace(/\s+/g, ' ').trim();
			return Array.from(document.querySelectorAll(%s)).map(e => norm(e.innerText || e.textContent)).filter(Boolean);
		})()`, mustJSON(selector)), &texts)
		cancel()
		if err == nil {
			lastTexts = texts
			for _, txt := range texts {
				if strings.Contains(txt, containsText) {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("e2e: ui/kit %s(%q) not found; saw %q", method, containsText, lastTexts)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
