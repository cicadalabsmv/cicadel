# UI design guide

Design clear, task-focused, accessible interfaces in Cicadel. Every project created with `cicadel startproject` includes a project-level `DESIGN.md` based on this guide so teams can grow it with their own design system, brand tokens, typography, and domain conventions.

> [!NOTE]
> When any guideline below conflicts with an established product convention, preserve the convention and the user's ability to complete the task. For example, an editorial publication benefits from an expressive display face, whereas an accounting tool should change fonts only for a concrete readability gain.

## Start every screen with the task

Before laying out a page, finish the sentence: **"I came here to ___."** Place the first piece of information or control that completes that task directly in view, without forcing people past redundant headings, banners, panels, or introductory prose.

Read the top of the screen aloud. Keep the shortest combination of breadcrumb, scope, and title that gives someone their bearings.

**Example — Invoices screen**

```text
Invoices                                      [ Create invoice ]

All   Unpaid   Overdue (4)

Invoice    Customer        Due date      Amount   Status
INV-1042   Northwind Co.   May 14, 2026  $1,240   Overdue
INV-1041   Harbor Studio   May 28, 2026    $860   Unpaid
```

This layout lets someone inspect late payments or create an invoice immediately. Omit low-value chrome: generic uppercase category kickers (`FINANCE HUB`), decorative status dots (`Live`), padded headings (`Invoice management`), paraphrase subtitles (`Effortlessly manage and track all your invoices in one place.`), and vague buttons (`Get started ->`).

Apply these first-screen rules with `pkg/ui/kit` (`PageHeader`, `Tabs`, `DataTable`, `StatGrid`):

- **Context above a title:** Omit generic uppercase eyebrows or kickers such as `WORKSPACE` or `OVERVIEW`. Show a parent name or breadcrumb only when two projects, teams, or tenants can share the same view name.
- **Description below a title:** Omit paraphrases of the heading. Keep a short line only when a scope, consequence, or constraint changes a decision (for example, `"Anyone with the link can view this file"` or `"Payments take one business day to settle"` beside a balance). If a screen is scoped to a client, show the client name.
- **Primary action:** Put the frequent next action in `kit.PageHeader` with a concrete verb and object (`Create invoice`). Group secondary tools beside the content they affect. A read-only report needs only a title.
- **Summary tiles (`kit.StatGrid`):** Include a metric tile only when the number changes what the reader does next. Turn actionable counts into filtered tabs or links (`Overdue (4)`—showing counts only when backed by real query data) and skip totals already visible in the list below.

## Make status indicators earn their space

Before adding a dot, pill, `kit.Badge`, ribbon, or counter, confirm its data source, when it changes, and what the user should do with it. If any of the three is missing, omit the indicator.

| Signal | Design standard |
| --- | --- |
| Routine health indicator (`System online` with a pulsing green dot) | Omit from routine screens. When service health actually affects the task, name the affected service and explain what still works. |
| Periodically refreshed view (`Live` badge) | Show an honest timestamp such as `Updated 9:41 am` (with time zone when relevant). If syncing fails, keep the last successful timestamp visible. |
| Avatar presence dot | Include presence only where it helps someone choose whom to contact. Provide a text equivalent (`sr-only` or visible text) and define when presence expires. |
| Pills around every category, date, and role | Render ordinary values as plain text in aligned columns. Reserve high-emphasis `kit.Badge` tones (`warning`, `danger`) for exceptions such as `Payment failed` or `Overdue`. |
| Promotional markers (`New`, `Pro`, `AI-powered`) | Keep promotional badges off routine controls. State plan limits before someone invests effort, and give release markers an expiry date. |
| Interactive vs. passive chips | Make active filter chips removable by keyboard and pointer (`<button>`). Style passive metadata quietly so users can predict what responds to clicks. |

**Uniform-state and grayscale check:** If every row in a list would show the same green `Active` badge, move that shared state into the active filter or heading; keep per-row badges for mixed sets where comparison matters. Verify the screen in grayscale so status distinctions never rely on color alone.

## Write copy in the user's vocabulary

Front-load the distinguishing word in navigation items, headings, and buttons so scanning the left edge works. Use one consistent name for each domain object across navigation, headings, buttons, dialogs, and flash messages.

| Avoid | Write instead |
| --- | --- |
| `Welcome back! Here's what's happening today.` | Lead with the work, such as `3 requests need review`. Skip greetings that delay recurring tasks. |
| `Unlock powerful insights with AI` | Name the exact action (`Summarize responses`) and disclose external data sharing before submission. |
| `Seamlessly streamline your workflow` | Name the concrete mechanism (`Send a reminder two days before each deadline`). |
| `No data found` | Distinguish first use (`No invoices yet` + `Create invoice` in `kit.EmptyState`) from filtered results (`No invoices match these filters` + `Clear filters`). |
| `Oops! Something went wrong.` | State what stopped, why (only when verified), and the next step (`Upload stopped. The file exceeds 20 MB. Choose a smaller file.`). |
| `Are you sure?` / `Yes` | Name the target, count, and recoverability (`Delete 6 drafts? Deleted drafts cannot be recovered.`) with explicit buttons (`Cancel` and `Delete drafts` via `kit.ConfirmAction`). |
| `Changes successfully saved!` | Show a quiet inline `Saved` state near the editor when confirmation matters; omit redundant toasts when the updated state is already obvious, and reserve `kit.FlashBanner` for post-redirect or non-obvious outcomes. |

Avoid filler marketing words (*seamless, elevate, effortless, powerful, supercharge, intuitive, all-in-one, with just a click*)—state a verifiable outcome or cut the phrase. Never fabricate customer quotes, logos, ratings, growth figures, or security guarantees.

## Choose a layout that fits the task

Match the page shell (`kit.AppShell`, `kit.AuthShell`, `kit.MarketingShell`) and structure to how people use the screen:

- **Repeated work (CRUD lists, queues, back offices):** Keep search, filters (`kit.SearchFilterBar`), and results close together. Maintain predictable row heights and consistent action placement. Preserve selection, scroll position, and active filters when returning from a detail view (via URL query parameters and progressive HTMX swaps).
- **Reading (articles, documentation, long records):** Use a comfortable line length (`max-w-prose`), clear heading hierarchy, and generous spacing between sections. Avoid floating controls that cover text, and keep text selectable and copyable.
- **Choosing (plans, tiers, side-by-side options):** Align comparable attributes across columns so billing periods, limits, and differences read at a glance. Explain the concrete reason behind any recommendation instead of adding an unexplained `Most popular` ribbon.
- **Discovery (landing and onboarding pages):** Lead with a specific promise backed by immediate evidence—for example, a transcription product pairs a short audio clip with its editable transcript so visitors can judge accuracy directly—rather than abstract graphics and three interchangeable feature cards.

### Build visual structure from the inside out

1. **Start with spacing and alignment, not chrome.** Group related items by proximity and align their edges. Put noticeably more space between distinct groups than within them before adding backgrounds, borders, or shadows.
2. **Match containers to data.** Use a list for sequences, `kit.DataTable` for comparison across columns, and `kit.Card` / `kit.CardGrid` for independently browsable items. Avoid nesting a card inside a card unless the inner element has a separate purpose.
3. **Add boundaries sparingly.** Introduce separation only where adjacent groups could be mistaken for one another. Try whitespace or a single `border-border` divider before stacking tinted panels, outlines, and drop shadows together.
4. **Size columns to content.** Give primary names room to breathe. Right-align numeric amounts with `tabular-nums`, keep units in a stable column or position, and format dates unambiguously.
5. **Preserve priorities on narrow viewports.** Move secondary metadata into a disclosure or detail page while keeping the identifier, decisive value, and primary action visible. Scope horizontal scrolling strictly to genuinely wide tables.

## Give the product a recognizable visual voice

Build character around one detail rooted in the subject matter: a tide planner can use the tide curve itself as the time selector; an editorial archive can foreground issue numbers and generous image captions; a payroll tool can stand out through exceptionally legible pay breakdowns.

- **Typography:** Start with the project's base font stack (`--font-sans`). Assign distinct roles for page titles, section headings, body copy, and labels using size, weight, and spacing before adding a second typeface. Reserve all-caps with wide tracking for short, infrequent labels—never as decorative eyebrows above headings.
- **Color:** Define and use semantic Tailwind v4 `@theme` tokens in `project/styles/input.css` (`--color-brand`, `--color-brand-fg`, `--color-surface`, `--color-surface-muted`, `--color-border`, `--color-ink`, `--color-ink-muted`, `--color-success`, `--color-warning`, `--color-danger`, `--color-danger-fg`). Use one consistent accent for actions and selection, keep warning and error tones consistent, keep secondary text legible, and verify actual foreground/background contrast in every theme.
- **Shape and elevation:** Match corner radii (`--radius-card`) to component scale. Keep dense table rows clean and flat. Reserve shadows for surfaces that overlap other content (menus, popovers, dialogs). Skip decorative gradient text, glowing borders, frosted-glass panels, and colored side rails that convey no information.
- **Icons:** Use a single coherent icon family and optical size (inline static `<svg>` or `ui.LoadIcons` + `icons.Icon`). Omit decorative sparkles beside routine controls and avoid prefixing every heading with an icon. Pair unfamiliar actions with visible text and give every icon-only button an accessible name (`aria-label`).
- **Imagery:** Show the real object, process, or outcome users came to evaluate. Crop around the decisive detail, check mobile crops for lost context, and provide concise, informative `alt` text (or `alt=""` for purely decorative visuals).
- **Charts and metrics:** Name the measure and time period clearly. Label series directly where space permits, distinguish missing data from zero, give trend arrows an explicit baseline, and state whether an increase is desirable.

## Forms, feedback, motion, input, and resilience

Build interactions to behave predictably with server rendering, progressive HTMX ([Add interactive behavior](htmx.md)), and full keyboard access:

- **Forms (`kit.FormCard`, `kit.ModelForm`, `ui/form`):** Keep persistent visible `<label>` elements—never rely on placeholder text alone. Put format hints and limits beside inputs before submission. Preserve user input on validation failure (`422`), bind error messages directly to their fields, explain why any blocked action is unavailable, and render `sessions.CSRFToken` in a hidden `csrf_token` field on every POST form.
- **Feedback:** Show progress where the user triggered the action and prevent duplicate submissions. Reserve layout space for asynchronously loaded fragments so the page does not jump. Distinguish a slow request from an empty result, and provide a recovery path after a failure.
- **Motion:** Use transitions only to clarify where an item moved or how a panel opened. Omit continuous pulses, bouncing arrows, cursor trails, and staggered reveals that delay access. Respect `prefers-reduced-motion` and keep frequent actions immediate.
- **Keyboard and touch input:** Ensure Tab order follows visual reading order, `:focus-visible` outlines remain clear, interactive elements activate from the keyboard, dialogs dismiss cleanly and return focus to their trigger, hover actions have touch equivalents, and sticky headers leave focused controls uncovered.
- **Resilience:** Design for long or translated titles, large numbers, missing images, zero results, a single result, hundreds of rows (`pkg/paginate` + `kit.Pagination`), restricted permissions (fail-closed controls), and enlarged text. Keep primary identifiers and actions reachable in every case.

## Build a design system around Cicadel's components

Cicadel ships a typed, server-rendered component architecture (`pkg/ui` and `pkg/ui/kit`). Grow an application's UI as a cohesive design system rather than disconnected page templates:

- **Define visual tokens once (`project/styles/input.css`):** Treat the Tailwind v4 `@theme` block as the single source of truth for brand, surface, ink, border, status, typography, and radius tokens. Extend tokens there instead of scattering one-off hex colors or arbitrary shades across pages. See [Style with Tailwind](tailwind.md).
- **Start from `pkg/ui/kit`, then compose domain components:** Build standard shells, headers, tables, forms, alerts, and empty states with `pkg/ui/kit` primitives rather than raw unstyled HTML. Whenever a domain pattern repeats across screens (such as a billing summary, status row, or filter bar), promote it into a reusable `ui.Definition[Props, Slots]` component with `go tool cicadel generate component <app>:<Name>` (or `go tool cicadel ui new`).
- **Encode visual rules in typed `Props` and `Slots`:** Express allowed variants, tones, sizes, and required regions as exported `Props` and `Slots` fields—backed by `Defaults` and `Validate`—instead of passing ad-hoc utility class strings from every page. Keep pages declarative: handlers pass domain data and `ui.Content` slots (`Children` and named slots) down into components. See [The component layer](component-ui.md) and [Write components](component-authoring.md).
- **Share and override explicitly:** Export reusable app components via `App.Components`. When customizing a shared or third-party component's appearance for a project, register an explicit `App.ComponentOverrides` entry that preserves its `Props` and `Slots` contract rather than duplicating markup per route. List shared component module paths in `ui.css.json` (`packages`) so Tailwind scans their classes.
- **Reuse before adding, and respect CSP rules:** Run `go tool cicadel ui list --json` to inspect existing exported components before creating new primitives. Write complete literal Tailwind utility classes in `.templ` and Go (never concatenate class names in Go), avoid inline `style="..."`, `<style>`, or `<script>`, and generate links with `urls.Reverse` (`urls.Current` / `urls.Namespace` for active navigation).
- **Verification commands:** Rebuild and validate after UI edits, then audit rendered pages on desktop and mobile viewports:

```sh
go tool cicadel ui list --json
go tool cicadel ui build
go tool cicadel ui check --json
go tool cicadel dev check-page / --viewport desktop,mobile
go tool cicadel dev snapshot /
go tool cicadel dev screenshot /
```

## Pre-ship design review

Before shipping a screen or component, glance at the rendered page for five seconds, then complete the primary task end-to-end with realistic data:

- [ ] Can a first-time user immediately identify the page, scope, and primary next action?
- [ ] Can a returning user start working without passing an introductory banner or marketing copy?
- [ ] Does every badge, dot, and number have a verified data source and a clear purpose?
- [ ] Can users tell controls from passive labels and warnings from normal states without relying on color?
- [ ] Are permissions, costs, deadlines, privacy disclosures, and irreversible consequences clear before action?
- [ ] Do loading, empty, error, offline, and success states make sense on both desktop and mobile viewports?
- [ ] Does the screen include a detail grounded specifically in this product's domain?
- [ ] Do `go tool cicadel ui build`, `go tool cicadel ui check --json`, and `go tool cicadel dev check-page` (desktop and mobile) pass cleanly?
