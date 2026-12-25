# Cicadel documentation website

Hugo builds the static site at https://cicadel.dev. Cloudflare Workers Static Assets serves the pages, fonts and machine-readable guides. Search uses a local JSON index.

## Build and verify

Use Hugo 0.169.0, the Go version in the root `go.mod`, Python 3 and Node.js 22 or later. Run these commands from `website/`.

```sh
npm ci
npm run build
npm run check
node --check static/app.js
node --check static/cicada.js
node --check static/theme.js
node scripts/test-search.cjs
python3 scripts/test-check-urls.py
python3 scripts/check-urls.py
python3 scripts/test-versions.py
python3 scripts/test-examples.py
npx wrangler deploy --dry-run
```

Set `HUGO` to an absolute executable path to choose a local binary. The build recreates `content/`, `assets/diagrams/` and `public/`. Keep generated files out of Git.

`npm run verify` runs the whole suite without deploying. For faster theme iteration, use `npm run verify -- --skip-examples --offline`. These options skip the Go example builds and external HTTP link checks. The URL checker still checks repository links against Git and uses `gh` for workflow runs.

## Authoring and design

Edit the original Markdown in `docs/` or a module README. Use [Writing the docs](../docs/writing-docs.md) for conventions. Add each guide to `data/navigation.json`. The build rewrites links for the selected version and generates the search index.

The overview uses `layouts/partials/home/` and `static/home.css`. The task tracker shows a model and SQL migration, a transactional River job, an htmx component and an integration test. All four examples remain readable without JavaScript. Run `python3 scripts/test-examples.py` to compile the snippets and exercise the form. Set `CICADEL_TEST_DATABASE_URL` to also test the migration and River job on a disposable PostgreSQL database.

Start each homepage section with its heading. Never add a decorative eyebrow, kicker or other label above a heading. Put supporting copy below the heading. `scripts/check.py` enforces this on every version of the homepage.

Keep the JSON API throughput and p95 latency in `data/benchmarks.json` in sync with the offset pagination runs in the [benchmark guide](../docs/benchmarks.md). The overview calculates throughput ratios relative to vanilla Django.

The shared colors, sticky header, navigation and article layout live in `static/style.css`. Keep both palettes in `static/syntax.css` readable on their matching code surfaces. Geist and Geist Mono are self-hosted under `static/fonts/` with their SIL OFL license. The theme follows the system preference until the reader chooses one.

The overview uses a navigation drawer at every width. Guides keep their navigation visible on wide screens. Use Command/Ctrl K or `/` for search, arrow keys for results and Escape to dismiss. The showcase tabs also support Home and End.

The mark comes from `design/`. Regenerate the ASCII layers in `data/cicada.json` with `python3 scripts/cicada-ascii.py` and Pillow. The adult silhouette is present in the HTML. `static/cicada.js` plays the shell animation once unless the reader prefers reduced motion.

## Documentation exports

- `/llms.txt` indexes development guides and links to each version. `/llms-full.txt` contains the complete development application bundle.
- `/en/VERSION/llms.txt` and `/en/VERSION/llms-full.txt` serve application guides and the supplemental sources in `data/application-sources.json`.
- `/en/VERSION/framework/` holds separate indexes and bundles for framework design and contributor material.
- `/en/VERSION/GROUP/PAGE/index.md` contains each guide. Sections and overviews also have Markdown copies.
- `/en/VERSION/sources/PATH.md` serves supplemental documents outside navigation.

The two audiences together cover Markdown in `docs/` (including `docs/skills/`), `contrib/` and `examples/`, plus the project README, changelog, security policy and this guide. Each audience has a `llms-manifest.json` inventory. HTML advertises Markdown with `rel="alternate"` and the index with `rel="describedby"`. HTTP responses link to the root index.

## Versions

The root redirects to `/en/dev/`. The initial `versions.json` contains only the working tree. After the first release tag is published, register it with full Git history available.

```sh
python3 scripts/add-version.py v0.1.0
npm run build
npm run check
```

Commit the updated manifest. Each release records an immutable commit SHA for its content, navigation and supplemental guides. Keep published versions in the manifest. The version test simulates a release and changes the working tree to check isolation.

## Publish to cicadel.dev

Set `CLOUDFLARE_ACCOUNT_ID` for the public domain. Authenticate with `npx wrangler login` or supply `CLOUDFLARE_API_TOKEN` through the environment. Keep credentials out of Git.

Run `npm run publish` to verify, deploy `public/` to the single `cicadel-docs` Worker in `wrangler.jsonc`, and check the live deployment. Run `python3 scripts/check-live.py` separately to compare the deployed exports, fonts, scripts and styles with the build, and test the redirect and 404 response.

The optional zone rule in `cloudflare/browser-integrity-rule.json` skips Browser Integrity Check for GET and HEAD on cicadel.dev so plain HTTP readers can fetch documentation. Manage the rule separately through the Cloudflare Rulesets API.
