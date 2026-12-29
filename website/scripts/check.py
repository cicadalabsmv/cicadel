"""Validate generated internal links, fragments, search entries and version routes."""
import json
import re
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urlsplit
SITE = Path(__file__).resolve().parents[1]
PUBLIC = SITE / 'public'
# Keep in step with website/scripts/build.py.
SOURCE_FOLDERS = ('docs', 'contrib', 'examples')
ROOT_SOURCES = ('README.md', 'CHANGELOG.md', 'SECURITY.md', 'website/README.md')
class Page(HTMLParser):
    def __init__(self, path):
        super().__init__(); self.links = []; self.ids = set()
        self.feed(path.read_text())
    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if 'id' in attrs: self.ids.add(attrs['id'])
        if tag in ('a', 'link') and 'href' in attrs: self.links.append(attrs['href'])
        if tag in ('script', 'img') and 'src' in attrs: self.links.append(attrs['src'])
pages = {p: Page(p) for p in PUBLIC.rglob('*.html')}
files = {str(p.relative_to(PUBLIC)) for p in PUBLIC.rglob('*') if p.is_file()}
errors = []
for path, page in pages.items():
    for link in page.links:
        url = urlsplit(link)
        if url.scheme or url.netloc: continue
        target = (PUBLIC / unquote(url.path).lstrip('/')) if url.path.startswith('/') else path.parent / unquote(url.path)
        if not url.path: target = path
        if target.is_dir(): target /= 'index.html'
        target = target.resolve()
        if str(target.relative_to(PUBLIC)) not in files: errors.append(f'{path.relative_to(PUBLIC)}: missing {link}')
        elif url.fragment and target in pages and unquote(url.fragment) not in pages[target].ids:
            errors.append(f'{path.relative_to(PUBLIC)}: missing fragment {link}')
index = json.loads((PUBLIC / 'index.json').read_text())
assert index, 'Search index is empty'
for entry in index:
    assert entry['title'] and entry['text'] and (PUBLIC / entry['url'].lstrip('/') / 'index.html').exists(), entry


class Homepage(HTMLParser):
    def __init__(self, path):
        super().__init__()
        self.nodes = {}
        self.roles = {}
        self.classes = {}
        self.assets = set()
        self.tags = []
        self.previous_end = None
        self.feed(path.read_text())
        self.close()

    def handle_endtag(self, tag):
        self.previous_end = tag

    def handle_starttag(self, tag, attrs):
        node = dict(attrs)
        if tag in ('h1', 'h2', 'h3', 'h4', 'h5', 'h6'):
            # Ensure no decorative label element precedes a heading.
            previous = self.previous_end or self.tags[-1]
            assert previous not in ('p', 'span', 'small'), f'Remove label above {tag}: {node}'
        self.previous_end = None
        self.tags.append(tag)
        if 'id' in node:
            assert node['id'] not in self.nodes, f'Duplicate home id: {node["id"]}'
            self.nodes[node['id']] = node
        for name in node.get('class', '').split():
            assert not re.search(r'(^|[-_])(eyebrow|kicker)($|[-_])', name, re.I), f'Homepage label: {name}'
            self.classes.setdefault(name, []).append(node)
        if 'role' in node:
            self.roles.setdefault(node['role'], []).append(node)
        if tag in ('script', 'img') or (tag == 'link' and node.get('rel') in ('stylesheet', 'preload', 'icon')):
            asset = node.get('src') or node.get('href')
            assert asset and asset.startswith('/') and not urlsplit(asset).netloc, node
            self.assets.add(asset)
        if tag == 'button':
            assert node.get('type') == 'button', node
        if tag == 'link' and node.get('rel') == 'canonical':
            self.canonical = node['href']


def check_homepage(version):
    path = PUBLIC / 'en' / version / 'index.html'
    home = Homepage(path)
    has_video = version == 'dev' or tuple(map(int, version.split('-')[0].split('.')[:2])) >= (0, 2)
    html = path.read_text()
    main = html.split('<main ', 1)[1].split('</main>', 1)[0]
    prefix = f'/en/{version}/'
    assert all(link.startswith(prefix) for link in pages[path].links if link.startswith('/en/'))
    if has_video:
        assert 'workflow-review' in home.nodes and '#workflow-review' in pages[path].links
        assert 'cicadel e2e record --viewport iphone,pixel,desktop --profile showcase --frame' in main
        assert '/review.js' in home.assets
        assert all(term in main for term in ('Proof-Driven Development', 'Error-driven', 'Test-driven', 'Proof-driven',
                                             'Your tests passed.', 'switch roles',
                                             'branded demo', 'macOS', 'iPhone', 'Google Pixel', 'chaptered'))
        assert len(home.classes['browser']) == 1 and len(home.classes['iphone']) == 1
        assert len(home.classes['pixel']) == 1 and home.classes['screens'][0]['aria-label']
        assert home.nodes['review-play']['aria-label'] and home.nodes['review-time']['aria-label']
        assert home.nodes['review-time']['type'] == 'range'
        assert home.classes['roles'][0]['role'] == 'group' and home.classes['roles'][0]['aria-label']
        assert re.findall(r'aria-pressed="(true|false)"', main) == ['true', 'false']
        guides = ('topics/workflows-and-e2e/', 'howto/static-sites/')
    else:
        assert 'workflow-review' not in home.nodes and '/review.js' not in home.assets
        assert not re.search(r'proof-driven|workflow-review|video|cicadel e2e|cicadel workflows|workflows-and-e2e|static[- ]sites?|staticsite', main, re.I)
        assert '#quickstart' in pages[path].links and 'Explore the code' in main
        guides = ('topics/testing/', 'topics/migrations/')
    for guide in (*guides, 'intro/tutorial/', 'howto/codegen-cookbook/', 'topics/model-forms/',
                  'howto/component-authoring/', 'howto/security-headers/', 'ref/api/'):
        assert f'href="{prefix}{guide}"' in main, (version, guide)
    assert home.canonical == f'https://cicadel.dev/en/{version}/'
    assert home.tags.count('h1') == 1 and home.tags.count('main') == 1
    ids = {'theme', 'version', 'search-open', 'search-dialog', 'search-input', 'search-status',
           'search-close', 'search-results', 'menu-toggle', 'menu-close', 'sidebar', 'scrim',
           'copy-status', 'documentation', 'headline', 'quickstart', 'architecture', 'benchmarks'}
    assert ids <= home.nodes.keys(), ids - home.nodes.keys()
    assert home.nodes.keys().isdisjoint({'from-django', 'how-it-works'})
    assert home.nodes['sidebar'] in home.classes['sidebar']
    assert home.nodes['menu-toggle']['aria-controls'] == 'sidebar'
    assert home.nodes['menu-toggle']['aria-expanded'] == 'false'
    assert home.nodes['copy-status']['role'] == 'status'
    assert 'go tool cicadel startproject myapp example.com/myapp' in main
    assert 'cicada' not in home.nodes and 'ascii-scene' not in home.classes and '/cicada.js' not in home.assets
    assert 'spark' not in home.nodes and 'spark-stage' not in home.classes
    assert {'/spark.js', '/spark.webp', '/wings.js'}.isdisjoint(home.assets)
    assert 'specimen' in home.classes
    assert main.index('id="architecture"') < main.index('id="quickstart"') < main.index('id="benchmarks"') < main.index('id="documentation"')
    if has_video:
        assert main.index('id="workflow-review"') < main.index('id="architecture"')
    assert 'hero-preview' not in home.classes and home.nodes.keys().isdisjoint({'wing-motion', 'wing-switch'})
    assert all(logo['aria-hidden'] == 'true' for logo in home.classes['logo'])
    marks = re.findall(r'<svg class="logo"[^>]*>(.*?)</svg>', html, re.S)
    favicon = (PUBLIC / 'favicon.svg').read_text()
    paths = re.findall(r'<path fill="([^"]+)" d="([^"]+)"', favicon)
    assert paths and len(marks) == 2
    for mark in marks:
        assert re.findall(r'<path fill="([^"]+)" d="([^"]+)"', mark) == paths, 'Mismatched logo and favicon'
    assert 'id="tab-resource"' in main and 'NewResource' in main
    overview = main.split('id="quickstart"', 1)[0]
    assert not re.search(r'NewResource|TenantScope|Argon2id|SHA-256|Fetch Metadata', overview)
    for title in ('Everything built in', 'Safe by default', 'One fast Go binary', 'Built for humans &amp; agents'):
        assert title in overview
    assert len(home.roles['tablist']) == 1 and all(t['aria-label'] for t in home.roles['tablist'])
    assert len(home.roles['tab']) == len(home.roles['tabpanel']) == 5
    assert len(home.classes['copy-code']) == len(home.classes['codeblock']) == (8 if has_video else 7)
    assert all(button.get('aria-label') for button in home.classes['copy-code'])
    for i, name in enumerate(('structure', 'resource', 'jobs', 'ui', 'testing')):
        tab = home.roles['tab'][i]
        first = i == 0
        assert tab['id'] == 'tab-' + name and tab['aria-selected'] == ('true' if first else 'false')
        assert tab['tabindex'] == ('0' if first else '-1')
        panel = home.nodes[tab['aria-controls']]
        assert panel['role'] == 'tabpanel' and panel['aria-labelledby'] == tab['id']
        assert panel['tabindex'] == '0' and 'hidden' not in panel  # All steps work without JS.
    benchmarks = json.loads((SITE / 'data/benchmarks.json').read_text())
    assert set(benchmarks) == {'speed'}
    assert len(home.classes['bar']) == len(benchmarks['speed']) == 3
    assert home.tags.count('table') == 0 and home.tags.count('article') == 4
    assert {'/app.js', '/favicon.svg', '/theme.js', '/style.css', '/home.css', '/syntax.css',
            '/fonts/Geist-Variable.woff2', '/fonts/GeistMono-Variable.woff2'} <= home.assets
    assert (PUBLIC / 'alpine.svg').is_file() and '/alpine.svg' in (PUBLIC / 'home.css').read_text()
    assert 'ZgotmplZ' not in html
    guide = f'/en/{version}/howto/benchmarks/'
    markdown = (PUBLIC / guide.lstrip('/') / 'index.md').read_text()
    assert not re.search(r'pre-knee|p50|p95|p99|codegen-results', main, re.I)
    chart = main.split('<ul class="chart"', 1)[1].split('</ul>', 1)[0]
    rows = re.findall(r'<li[^>]*>(.*?)</li>', chart, re.S)
    runs = benchmarks['speed']
    assert len(rows) == len(runs)
    baseline = next(run['rps'] for run in runs if run['name'] == 'Vanilla Django')
    peak = max(run['rps'] for run in runs)
    for row, run, bar in zip(rows, runs, home.classes['bar']):
        rps, p95 = f"{run['rps']:,.0f}", f"{run['p95']:.2f}"
        pair = f"{run['pre_knee_p50']:.2f} / {run['pre_knee_p99']:.2f}"
        name = 'Django' if run['name'] == 'Vanilla Django' else f"{run['name']} {run['config']}"
        visible = re.sub(r'<[^>]*>', '', row)
        assert all(value in visible for value in (name, f"{run['rps']/baseline:.1f}×", rps + ' req/s')), run
        size = float(re.search(r'--size:([0-9.]+)', bar['style']).group(1))
        assert abs(size - run['rps']/peak) < 0.0001
        assert f'| Offset | {rps} | {p95} ms | {pair} ms |' in markdown, run
    assert '8.0×' in main and '6.1×' in main and '1.0×' in main
    assert '| Cursor | 14,134 | 199.29 ms | 0.17 / 6.88 ms |' in markdown
    assert '13/13' in markdown and markdown.count('(`0` `.templ`)') == 2
    for manual, resource in [(622, 100), (664, 148), (348, 79)]:
        assert any(f'| {manual} (' in line and f'| {resource} (' in line for line in markdown.splitlines())
    assert all(link in pages[path].links for link in (
        f'/en/{version}/intro/tutorial/', f'/en/{version}/llms.txt',
        f'/en/{version}/howto/component-authoring/', f'/en/{version}/ref/api/',
        guide + '#speed-benchmark', guide + '#boilerplate-reduction-benchmark', '#benchmarks', '#architecture',
        f'/en/{version}/topics/extensions/#jobs',
    ))


for version in json.loads((SITE / 'versions.json').read_text()):
    check_homepage(version['name'])
print('Checked overview navigation, accessibility, tutorial, benchmarks and local assets.')
assert (PUBLIC / '404.html').exists()
if errors: raise SystemExit('\n'.join(errors))
print(f'Checked {len(pages)} HTML pages, all internal links and fragments, and {len(index)} searchable documents.')

# Validate the LLM index against a machine-readable inventory of every source.
for version in json.loads((SITE / 'versions.json').read_text()):
    prefix = PUBLIC / 'en' / version['name']
    audiences = []
    for folder in (prefix, prefix / 'framework'):
        entries = json.loads((folder / 'llms-manifest.json').read_text())
        index_text = (folder / 'llms.txt').read_text()
        bundle = (folder / 'llms-full.txt').read_text()
        sources = {e['source'] for e in entries}
        assert len(sources) == len(entries)
        audiences.append(sources)
        assert index_text.startswith('# Cicadel ')
        for entry in entries:
            assert entry['url'] in index_text, entry
            assert f'Source: `{entry["source"]}`' in bundle, entry
            markdown = PUBLIC / urlsplit(entry['url']).path.lstrip('/')
            assert markdown.is_file() and markdown.stat().st_size, entry
            assert markdown.read_text() in bundle, f'Incomplete bundle: {entry["source"]}'
        print(f'Validated {len(entries)} complete Markdown documents in {folder.relative_to(PUBLIC)}.')
    assert audiences[0].isdisjoint(audiences[1])
    if version['ref']:
        import subprocess
        candidates = subprocess.check_output(['git', 'ls-tree', '-r', '--name-only', version['ref']], cwd=SITE.parent, text=True).splitlines()
    else:
        candidates = [str(p.relative_to(SITE.parent)) for folder in SOURCE_FOLDERS for p in (SITE.parent / folder).rglob('*.md')]
        candidates += [p for p in ROOT_SOURCES if (SITE.parent / p).is_file()]
    expected = {p for p in candidates if p.endswith('.md') and (p.startswith(tuple(f + '/' for f in SOURCE_FOLDERS)) or p in ROOT_SOURCES)}
    assert audiences[0] | audiences[1] == expected, 'Incomplete documentation export'

    assert 'docs/tutorial.md' in audiences[0]
    assert 'docs/philosophy.md' in audiences[1]

for path in [*PUBLIC.rglob('*.md'), *PUBLIC.rglob('llms.txt')]:
    # Check navigational links, not literal Markdown snippets inside code samples.
    text = re.sub(r'^```[^\n]*\n.*?^```[^\n]*$', '', path.read_text(), flags=re.M | re.S)
    for link in re.findall(r'\]\((https://cicadel\.dev/[^\s)]+)\)', text):
        dest = PUBLIC / unquote(urlsplit(link).path).lstrip('/')
        if dest.is_dir(): dest /= 'index.html'
        assert str(dest.relative_to(PUBLIC)) in files, f'{path}: broken Markdown link {link}'
assert (PUBLIC / 'llms-full.txt').read_text() == (PUBLIC / 'en/dev/llms-full.txt').read_text()

for path, page in pages.items():
    if '/en/' in str(path) and path.parent != PUBLIC / 'en':
        html = path.read_text()
        assert 'text/markdown' in html, f'Missing Markdown discovery: {path}'
        assert 'describedby' in html, f'Missing llms.txt discovery: {path}'
for font in ('Geist-Variable', 'GeistMono-Variable'):
    assert (PUBLIC / 'fonts' / (font + '.woff2')).read_bytes()[:4] == b'wOF2'
print('LLM discovery links, Markdown targets and self-hosted font files passed.')


def luminance(hex_color):
    """Relative luminance for sRGB colors in the syntax stylesheet."""
    if len(hex_color) == 3:
        hex_color = ''.join(c * 2 for c in hex_color)
    channels = [int(hex_color[i:i+2], 16) / 255 for i in (0, 2, 4)]
    linear = [v / 12.92 if v <= 0.04045 else ((v + 0.055) / 1.055) ** 2.4 for v in channels]
    return sum(v * weight for v, weight in zip(linear, (0.2126, 0.7152, 0.0722)))


style = (PUBLIC / 'style.css').read_text()
syntax = (PUBLIC / 'syntax.css').read_text()
light = re.search(r':root\.light\s*\{([^}]*)\}', style).group(1)
assert re.search(r'--code-bg:\s*#f6f8fa;', light, re.I)
assert re.search(r'--code-text:\s*#1f2328;', light, re.I)
for selector in (r':root', r':root\.light'):
    palette = re.search(selector + r'\s*\{([^}]*)\}', style).group(1)
    colors = dict(re.findall(r'--([\w-]+):\s*#([a-fA-F0-9]+);', palette))
    for fg, bg in [('accent-ink', 'accent'), ('code-text', 'code-bg'),
                   *((fg, bg) for fg in ('accent', 'text', 'muted') for bg in ('bg', 'bg-raised', 'surface'))]:
        low, high = sorted((luminance(colors[fg]), luminance(colors[bg])))
        assert (high + 0.05) / (low + 0.05) >= 4.5, f'Low {selector} contrast for {fg} on {bg}'
for sheet in (style, syntax, (PUBLIC / 'home.css').read_text()):
    assert not re.search(r'@import|url\(\s*[\x22\x27]?(?:https?:)?//', sheet, re.I)
tokens = re.findall(r'\.light \.chroma[^{}]*\{([^}]*)\}', syntax)
assert tokens, 'Missing light syntax theme'
for rule in tokens:
    colors = dict(re.findall(r'(?:^|;)\s*(color|background-color):\s*#([a-fA-F0-9]+)', rule))
    if 'color' not in colors:
        continue
    background = colors.get('background-color', 'f6f8fa')
    low, high = sorted((luminance(colors['color']), luminance(background)))
    assert (high + 0.05) / (low + 0.05) >= 4.5, f'Low light-theme syntax contrast: {rule}'
print('Local stylesheets and light syntax contrast passed.')
