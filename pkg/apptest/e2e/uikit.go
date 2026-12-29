package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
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
	if err := k.clickVisibleNavLink(label, 500*time.Millisecond); err == nil {
		return nil
	}

	// Open mobile navigation drawer if present and closed.
	if k.page.isRecording() {
		pacing := k.page.activePacing()
		ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, k.page.timeout+pacing.MaxMove+pacing.ScrollSettle+pacing.PostClickDelay+k.page.slowMoDelay()))
		type togglePosRect struct {
			Found    bool    `json:"found"`
			X        float64 `json:"x"`
			Y        float64 `json:"y"`
			BX       float64 `json:"bx"`
			BY       float64 `json:"by"`
			BW       float64 `json:"bw"`
			BH       float64 `json:"bh"`
			Scrolled bool    `json:"scrolled"`
		}
		findToggleJS := func(allowScroll bool) string {
			return fmt.Sprintf(`(() => {
				const allowScroll = %t;
				const isVis = el => {
					if (!el || !el.isConnected || el.hidden) return false;
					const st = window.getComputedStyle(el);
					if (!st || st.display === 'none' || st.visibility === 'hidden' || st.opacity === '0') return false;
					const r = el.getBoundingClientRect();
					return r.width > 0 && r.height > 0;
				};
				const inVP = r => (
					r.top >= 4 && r.left >= 4 &&
					r.bottom <= (window.innerHeight || document.documentElement.clientHeight) - 4 &&
					r.right <= (window.innerWidth || document.documentElement.clientWidth) - 4
				);
				let target = null;
				const summary = document.querySelector('summary[aria-label="Toggle navigation"], header details > summary');
				if (summary && isVis(summary)) {
					const details = summary.closest('details');
					if (details && !details.open) {
						target = summary;
					}
				}
				if (!target) {
					const btn = document.querySelector('button[aria-label*="Toggle navigation" i], button[aria-label*="menu" i], [data-mobile-nav-toggle]');
					if (btn && isVis(btn)) {
						target = btn;
					}
				}
				if (!target) return {found: false};
				let scrolled = false;
				if (allowScroll && !inVP(target.getBoundingClientRect())) {
					target.scrollIntoView({behavior: 'smooth', block: 'center', inline: 'center'});
					scrolled = true;
				}
				const r = target.getBoundingClientRect();
				return {found: true, x: r.left + r.width/2, y: r.top + r.height/2, bx: r.left, by: r.top, bw: r.width, bh: r.height, scrolled};
			})()`, allowScroll)
		}
		var togglePos togglePosRect
		_ = k.page.browser.Evaluate(ctx, findToggleJS(true), &togglePos)
		if togglePos.Found {
			if togglePos.Scrolled && pacing.ScrollSettle > 0 {
				sleepCtx(ctx, pacing.ScrollSettle)
				var updated togglePosRect
				if err := k.page.browser.Evaluate(ctx, findToggleJS(false), &updated); err == nil && updated.Found {
					togglePos = updated
				}
			}
			_ = k.page.clickAtPoint(ctx, togglePos.X, togglePos.Y, video.Rect{X: togglePos.BX, Y: togglePos.BY, W: togglePos.BW, H: togglePos.BH}, video.PointerHand)
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
	} else {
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
	}

	return k.clickVisibleNavLink(label, k.page.timeout)
}

func (k *UIKit) clickVisibleNavLink(label string, waitTimeout time.Duration) error {
	labelJSON, _ := json.Marshal(label)
	recording := k.page.isRecording()
	smooth := "auto"
	if recording {
		smooth = "smooth"
	}
	if waitTimeout <= 0 {
		waitTimeout = k.page.timeout
	}
	deadline := time.Now().Add(waitTimeout)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), min(2*time.Second, waitTimeout))
		var pos struct {
			Found    bool    `json:"found"`
			X        float64 `json:"x"`
			Y        float64 `json:"y"`
			BX       float64 `json:"bx"`
			BY       float64 `json:"by"`
			BW       float64 `json:"bw"`
			BH       float64 `json:"bh"`
			Scrolled bool    `json:"scrolled"`
		}
		err := k.page.browser.Evaluate(ctx, fmt.Sprintf(`(() => {
			const needle = (%s).replace(/\s+/g, ' ').trim().toLowerCase();
			const smoothBehavior = %s;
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
			const inVP = r => (
				r.top >= 4 && r.left >= 4 &&
				r.bottom <= (window.innerHeight || document.documentElement.clientHeight) - 4 &&
				r.right <= (window.innerWidth || document.documentElement.clientWidth) - 4
			);
			for (const a of document.querySelectorAll('nav a[href], [role="navigation"] a[href], aside a[href]')) {
				if (!isVis(a)) continue;
				if (norm(a.innerText || a.textContent).includes(needle)) {
					const r0 = a.getBoundingClientRect();
					let scrolled = false;
					if (!inVP(r0)) {
						a.scrollIntoView({behavior: smoothBehavior, block: 'center', inline: 'center'});
						scrolled = true;
					}
					const r = a.getBoundingClientRect();
					return {found: true, x: r.left + r.width / 2, y: r.top + r.height / 2, bx: r.left, by: r.top, bw: r.width, bh: r.height, scrolled};
				}
			}
			return {found: false, x: 0, y: 0};
		})()`, string(labelJSON), mustJSON(smooth)), &pos)
		cancel()
		if err == nil && pos.Found {
			pacing := k.page.activePacing()
			clickCtx, clickCancel := context.WithTimeout(context.Background(), max(10*time.Second, k.page.timeout+pacing.MaxMove+pacing.ScrollSettle+pacing.PostClickDelay+k.page.slowMoDelay()))
			if recording && pos.Scrolled && pacing.ScrollSettle > 0 {
				sleepCtx(clickCtx, pacing.ScrollSettle)
				var updated struct {
					Found bool    `json:"found"`
					X     float64 `json:"x"`
					Y     float64 `json:"y"`
					BX    float64 `json:"bx"`
					BY    float64 `json:"by"`
					BW    float64 `json:"bw"`
					BH    float64 `json:"bh"`
				}
				if rErr := k.page.browser.Evaluate(clickCtx, fmt.Sprintf(`(() => {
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
							const r = a.getBoundingClientRect();
							return {found: true, x: r.left + r.width / 2, y: r.top + r.height / 2, bx: r.left, by: r.top, bw: r.width, bh: r.height};
						}
					}
					return {found: false};
				})()`, string(labelJSON)), &updated); rErr == nil && updated.Found {
					pos.X, pos.Y = updated.X, updated.Y
					pos.BX, pos.BY, pos.BW, pos.BH = updated.BX, updated.BY, updated.BW, updated.BH
				}
			}
			clickErr := k.page.clickAtPoint(clickCtx, pos.X, pos.Y, video.Rect{X: pos.BX, Y: pos.BY, W: pos.BW, H: pos.BH}, video.PointerHand)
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
	if !k.page.isRecording() {
		return k.fillFieldInstant(key, val)
	}

	pacing := k.page.activePacing()
	totalBudget := pacing.MaxMove*2 + pacing.MaxFieldType + pacing.ScrollSettle +
		pacing.HoverDelay + pacing.DropdownOpenDelay + pacing.DropdownHoverDelay +
		pacing.PressDuration*2 + pacing.PostTypeDelay + k.page.slowMoDelay()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, k.page.timeout+totalBudget))
	defer cancel()

	var probe struct {
		Found        bool                `json:"found"`
		Tag          string              `json:"tag"`
		InputTyp     string              `json:"input_type"`
		Checked      bool                `json:"checked"`
		X            float64             `json:"x"`
		Y            float64             `json:"y"`
		BX           float64             `json:"bx"`
		BY           float64             `json:"by"`
		BW           float64             `json:"bw"`
		BH           float64             `json:"bh"`
		Scrolled     bool                `json:"scrolled"`
		Options      []selectOptionProbe `json:"options,omitempty"`
		TargetIndex  int                 `json:"target_index,omitempty"`
		MatchedValue string              `json:"matched_value,omitempty"`
		Dark         bool                `json:"dark,omitempty"`
		FontSize     float64             `json:"font_size,omitempty"`
		Error        string              `json:"error,omitempty"`
	}
	probeJS := fmt.Sprintf(`(() => {
		const key = (%s).trim();
		const keyLower = key.toLowerCase();
		const val = %s;
		const norm = s => (s || '').replace(/\s+/g, ' ').trim();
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
		const findEl = () => {
			let el = null;
			const named = Array.from(document.querySelectorAll('[name="' + CSS.escape(key) + '"]'));
			if (named.length > 0) {
				if (named.every(n => n.tagName === 'INPUT' && (n.type || '').toLowerCase() === 'radio')) {
					const valLower = norm(val).toLowerCase();
					el = named.find(n => n.value === val) ||
						named.find(n => {
							if (n.id) {
								const lbl = document.querySelector('label[for="' + CSS.escape(n.id) + '"]');
								if (lbl && norm(lbl.textContent).toLowerCase() === valLower) return true;
							}
							const pl = n.closest('label');
							return pl && norm(pl.textContent).toLowerCase() === valLower;
						}) ||
						named[0];
				} else {
					el = named[0];
				}
			}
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
			return el;
		};
		const el = findEl();
		if (!el) return {found: false};
		const inVP = r => (
			r.top >= 4 && r.left >= 4 &&
			r.bottom <= (window.innerHeight || document.documentElement.clientHeight) - 4 &&
			r.right <= (window.innerWidth || document.documentElement.clientWidth) - 4
		);
		let scrolled = false;
		if (!inVP(el.getBoundingClientRect())) {
			el.scrollIntoView({behavior: 'smooth', block: 'center', inline: 'center'});
			scrolled = true;
		}
		const r = el.getBoundingClientRect();
		const tag = (el.tagName || '').toLowerCase();
		const inputType = tag === 'textarea' ? 'textarea' : (tag === 'select' ? 'select' : (el.type || 'text').toLowerCase());
		const out = {
			found: true,
			tag,
			input_type: inputType,
			checked: !!el.checked,
			x: r.left + r.width / 2,
			y: r.top + r.height / 2,
			bx: r.left,
			by: r.top,
			bw: r.width,
			bh: r.height,
			scrolled
		};
		if (tag === 'select') {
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
				if (opt.value === val || norm(opt.textContent) === norm(val)) {
					targetIndex = i;
					matchedValue = opt.value;
					break;
				}
			}
			if (targetIndex < 0) {
				return {found: true, tag, input_type: inputType, error: 'option not found: ' + val};
			}
			out.options = opts;
			out.target_index = targetIndex;
			out.matched_value = matchedValue;
			out.dark = isDarkBg(el);
			out.font_size = parseFloat(window.getComputedStyle(el).fontSize) || 14;
		}
		return out;
	})()`, mustJSON(key), mustJSON(val))

	if err := k.page.browser.Evaluate(ctx, probeJS, &probe); err != nil {
		return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
	}
	if !probe.Found {
		return fmt.Errorf("e2e: ui/kit FillForm: field %q not found by name, label, or placeholder", key)
	}
	if probe.Error != "" {
		return fmt.Errorf("e2e: ui/kit FillForm(%q): %s", key, probe.Error)
	}

	if probe.Scrolled && pacing.ScrollSettle > 0 {
		sleepCtx(ctx, pacing.ScrollSettle)
		_ = k.page.browser.Evaluate(ctx, probeJS, &probe)
	}

	box := video.Rect{X: probe.BX, Y: probe.BY, W: probe.BW, H: probe.BH}

	switch {
	case probe.Tag == "select":
		matchedVal := probe.MatchedValue
		if len(probe.Options) == 0 {
			matchedVal = val
		}
		info := selectDropdownInfo{
			Box:          box,
			CenterX:      probe.X,
			CenterY:      probe.Y,
			Options:      toVideoDropdownOptions(probe.Options),
			TargetIndex:  probe.TargetIndex,
			MatchedValue: matchedVal,
			Dark:         probe.Dark,
			FontSize:     probe.FontSize,
		}
		return k.page.selectDropdown(
			ctx,
			info,
			func() error {
				return k.focusFieldJS(ctx, key)
			},
			func(mv string) error {
				return k.applySelectValueJS(ctx, key, mv)
			},
		)

	case probe.InputTyp == "checkbox":
		want := val == "true" || val == "1" || val == "on"
		if probe.X > 0 || probe.Y > 0 {
			if probe.Checked != want {
				if err := k.page.clickAtPoint(ctx, probe.X, probe.Y, box, video.PointerHand); err != nil {
					return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
				}
			} else {
				// Already in desired state: glide smoothly, focus, and highlight
				// without sending a click that would toggle it off.
				if err := k.page.hoverAtPoint(ctx, probe.X, probe.Y, box, video.PointerHand); err != nil {
					return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
				}
				_ = k.focusFieldJS(ctx, key)
			}
		}
		if err := k.syncCheckedFieldJS(ctx, key, val, want); err != nil {
			return err
		}
		return nil

	case probe.InputTyp == "radio":
		want := val != "false" && val != "0" && val != "off"
		if probe.X > 0 || probe.Y > 0 {
			if want {
				if err := k.page.clickAtPoint(ctx, probe.X, probe.Y, box, video.PointerHand); err != nil {
					return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
				}
			} else {
				if err := k.page.hoverAtPoint(ctx, probe.X, probe.Y, box, video.PointerHand); err != nil {
					return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
				}
				_ = k.focusFieldJS(ctx, key)
			}
		}
		if err := k.syncCheckedFieldJS(ctx, key, val, want); err != nil {
			return err
		}
		return nil

	default:
		if probe.X > 0 || probe.Y > 0 {
			if err := k.page.focusAtPoint(ctx, probe.X, probe.Y, box, video.PointerText); err != nil {
				return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
			}
		}
		if pacing.TypeCharDelay > 0 && (probe.X > 0 || probe.Y > 0) && !isStructuredInputType(probe.InputTyp) {
			if err := k.setFieldValueJS(ctx, key, "", false); err != nil {
				return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
			}
			typed, typeErr := k.page.typeTextProgressive(ctx, val, isTextualInputType(probe.InputTyp), func(partial string) error {
				return k.setFieldValueJS(ctx, key, partial, false)
			})
			if typeErr != nil {
				return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, typeErr)
			}
			if typed {
				if err := k.setFieldValueJS(ctx, key, val, true); err != nil {
					return fmt.Errorf("e2e: ui/kit FillForm(%q): %w", key, err)
				}
			}
		} else {
			if err := k.fillFieldInstant(key, val); err != nil {
				return err
			}
		}
		if dwell := pacing.PostTypeDelay + k.page.slowMoDelay(); dwell > 0 {
			sleepCtx(ctx, dwell)
		}
		return nil
	}
}

func (k *UIKit) syncCheckedFieldJS(ctx context.Context, key, val string, want bool) error {
	var res struct {
		Found bool   `json:"found"`
		Error string `json:"error,omitempty"`
	}
	js := fmt.Sprintf(`(() => {
		const key = (%s).trim();
		const keyLower = key.toLowerCase();
		const val = %s;
		const want = %t;
		const norm = s => (s || '').replace(/\s+/g, ' ').trim();
		let el = null;
		const named = Array.from(document.querySelectorAll('[name="' + CSS.escape(key) + '"]'));
		if (named.length > 0) {
			if (named.every(n => n.tagName === 'INPUT' && (n.type || '').toLowerCase() === 'radio')) {
				const valLower = norm(val).toLowerCase();
				el = named.find(n => n.value === val) ||
					named.find(n => {
						if (n.id) {
							const lbl = document.querySelector('label[for="' + CSS.escape(n.id) + '"]');
							if (lbl && norm(lbl.textContent).toLowerCase() === valLower) return true;
						}
						const pl = n.closest('label');
						return pl && norm(pl.textContent).toLowerCase() === valLower;
					}) ||
					named[0];
			} else {
				el = named[0];
			}
		}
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
		if (!el) return {found: false};
		if (!!el.checked !== want) {
			el.checked = want;
			el.dispatchEvent(new Event('input', {bubbles: true}));
			el.dispatchEvent(new Event('change', {bubbles: true}));
		}
		return {found: true};
	})()`, mustJSON(key), mustJSON(val), want)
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

func (k *UIKit) focusFieldJS(ctx context.Context, key string) error {
	js := fmt.Sprintf(`(() => {
		const key = (%s).trim();
		const keyLower = key.toLowerCase();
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
		if (el) el.focus();
		return !!el;
	})()`, mustJSON(key))
	return k.page.browser.Evaluate(ctx, js, nil)
}

func (k *UIKit) applySelectValueJS(ctx context.Context, key, val string) error {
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
		if (!el) return {found: false};
		let ok = false;
		for (const opt of Array.from(el.options)) {
			if (opt.value === val || norm(opt.textContent) === norm(val)) {
				el.value = opt.value;
				ok = true;
				break;
			}
		}
		if (!ok) return {found: true, error: 'option not found: ' + val};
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

func (k *UIKit) setFieldValueJS(ctx context.Context, key, val string, finalize bool) error {
	var res struct {
		Found bool   `json:"found"`
		Error string `json:"error,omitempty"`
	}
	js := fmt.Sprintf(`(() => {
		const key = (%s).trim();
		const keyLower = key.toLowerCase();
		const val = %s;
		const finalize = %t;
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
		el.focus();
		const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
		const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
		if (!finalize || el.value !== val) {
			if (setter) setter.call(el, val);
			else el.value = val;
			el.dispatchEvent(new Event('input', {bubbles: true}));
		}
		if (finalize) {
			el.dispatchEvent(new Event('change', {bubbles: true}));
		}
		return {found: true};
	})()`, mustJSON(key), mustJSON(val), finalize)
	if err := k.page.browser.Evaluate(ctx, js, &res); err != nil {
		return err
	}
	if !res.Found {
		return fmt.Errorf("field %q not found", key)
	}
	if res.Error != "" {
		return fmt.Errorf("%s", res.Error)
	}
	return nil
}

func (k *UIKit) fillFieldInstant(key, val string) error {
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

		let el = null;
		const named = Array.from(document.querySelectorAll('[name="' + CSS.escape(key) + '"]'));
		if (named.length > 0) {
			if (named.every(n => n.tagName === 'INPUT' && (n.type || '').toLowerCase() === 'radio')) {
				const valLower = norm(val).toLowerCase();
				el = named.find(n => n.value === val) ||
					named.find(n => {
						if (n.id) {
							const lbl = document.querySelector('label[for="' + CSS.escape(n.id) + '"]');
							if (lbl && norm(lbl.textContent).toLowerCase() === valLower) return true;
						}
						const pl = n.closest('label');
						return pl && norm(pl.textContent).toLowerCase() === valLower;
					}) ||
					named[0];
			} else {
				el = named[0];
			}
		}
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
		} else if (el.type === 'radio') {
			el.checked = (val !== 'false' && val !== '0' && val !== 'off');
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
