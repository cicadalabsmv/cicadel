# Cicadel documentation website

The documentation site at https://cicadel.dev is a Cicadel application backed by SQLite, recorded migrations (`contrib/migrations`), typed `.templ` components, and `contrib/staticsite`. Run it dynamically during local development and freeze it into static HTML, Markdown, and LLM exports for Cloudflare Workers Static Assets. Search uses a local JSON index.

## Local development

Run the documentation app dynamically from `website/`:

```sh
go run . runserver
```

On startup, the app applies its recorded SQL migrations in `internal/site/migrations/`, ingests the working tree (`dev`) plus every pinned release commit from `versions.json` into a local SQLite database (`.cicadel-site.db` by default, or `DATABASE_URL` when set), and serves every HTML page, Markdown export, LLM bundle, search index, and static asset live.

## Build and verify

Use the Go version in the root `go.mod`, Python 3, and Node.js 22 or later. Run these commands from `website/`:

```sh
npm ci
go run github.com/cicadalabsmv/cicadel/cmd/cicadel ui check --json
go test -race ./...
go vet ./...
npm run build
go run . staticsite:check --json
npm run check
node --check static/app.js
node --check static/review.js
node --check static/theme.js
node scripts/test-search.cjs
python3 scripts/test-check-urls.py
python3 scripts/check-urls.py
python3 scripts/test-versions.py
python3 scripts/test-examples.py
npx wrangler deploy --dry-run
```

`npm run build` invokes `go run . staticsite:build` (or `CICADEL_WEBSITE_BIN` when pre-compiled) to freeze all routes, Markdown exports, LLM bundles, `index.json`, `sitemap.xml`, `404.html`, and static assets atomically into `public/` while enforcing read-only database access and 3-layer static-compatibility checks. Preview the built output locally with `go run . staticsite:serve` (or `cicadel static serve`). Keep `public/` and `.cicadel-site.db*` out of Git.

`npm run verify` runs the whole suite without deploying. For faster theme iteration, use `npm run verify -- --skip-examples --offline`. These options skip the Go example builds and external HTTP link checks. The URL checker still checks repository links against Git and uses `gh` for workflow runs.

## Authoring and design

Edit the original Markdown in `docs/` or a module README. Use [Writing the docs](../docs/writing-docs.md) for conventions. Add each guide to `data/navigation.json`. The build rewrites links for the selected version and generates the search index.

The shared shell and overview live in `internal/site/components.templ` (compiled with `cicadel ui generate` into `components_templ.go`) and `static/home.css`. The six homepage showcase snippets live in `data/showcase.json`. All five tabs remain readable without JavaScript. Run `python3 scripts/test-examples.py` to compile the snippets and exercise the form. Set `CICADEL_TEST_DATABASE_URL` to also test the migration, resource configuration and River job on a disposable PostgreSQL database.

The overview for `dev` and releases from 0.2 onward includes workflow recording and static sites. The 0.1 overview links to testing and migrations instead. Keep overview links and descriptions specific to the selected version.

Start each homepage section with its heading. Never add a decorative eyebrow, kicker or other label above a heading. Put supporting copy below the heading. `scripts/check.py` enforces this on every version of the homepage.

Keep `data/benchmarks.json` in sync with the offset pagination runs in the [benchmark guide](../docs/benchmarks.md). The overview compares peak throughput against vanilla Django. The benchmark guide covers latency, cursor pagination and code generation. The site checks the underlying data against each version’s guide. Check the authored line counts, template counts and security and quality checks against the [codegen suite](../benchmarks/codegen/README.md).

The shared colors, sticky header, navigation and article layout live in `static/style.css`. Keep both palettes in `static/syntax.css` readable on their matching code surfaces. Geist and Geist Mono are self-hosted under `static/fonts/` with their SIL OFL license. Pages default to the calm light theme until the reader switches to dark mode.

The overview uses a navigation drawer at every width. Guides keep their navigation visible on wide screens. Use Command/Ctrl K or `/` for search, arrow keys for results and Escape to dismiss. The showcase tabs also support Home and End.

Keep the paths and colors in `logoMark()` and `static/favicon.svg` identical. The overview hero pairs calm typography with a static architectural specimen illustrating structure, scale, and evidence using version-accurate details.

The Trailhead example uses the local `static/alpine.svg` illustration. On versions with workflow recording, `static/review.js` adds role selection, playback and seeking to the illustrated review. Without JavaScript the devices show a still frame.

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
