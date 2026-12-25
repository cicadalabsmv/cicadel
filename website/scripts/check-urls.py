"""Find broken URLs anywhere in the built documentation site.

Run after `npm run build`. Every absolute URL in the rendered HTML pages, and in
the Markdown and llms.txt exports, is checked:

- Links to the documentation site itself must resolve to a built file.
- Links into this repository on GitHub (`/blob/`, `/tree/`, `/raw/`) are checked
  against git: at `main`, the file must exist in the tree being published; at a
  release commit, it must exist in that commit.
- Release documentation is frozen at its commit and cannot be edited. A broken
  URL that appears only in frozen release pages is reported as a warning; fix
  it in dev. Anything in dev, in the shared theme or at `main` must pass.
- Every other URL is requested over HTTP. 404 and 410, unknown hosts and refused
  connections fail the check. Rate limits, server errors and timeouts are
  reported as warnings, since they say nothing about the link itself.

Relative links and `#fragments` are checked by check.py.

Usage: python3 scripts/check-urls.py [--offline]
`--offline` skips the HTTP requests for external sites.
"""
import concurrent.futures
import os
import re
import subprocess
import sys
import urllib.error
import urllib.request
from collections import defaultdict
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urlsplit

SITE = Path(__file__).resolve().parents[1]
ROOT = SITE.parent
PUBLIC = Path(os.environ.get('CICADEL_DOCS_PUBLIC', SITE / 'public'))
DOCS_HOST = 'cicadel.dev'
REPO = 'github.com/cicadalabsmv/cicadel'
REPO_PAGES = {'', '/issues', '/pulls', '/releases', '/blob/main/LICENSE'}
USER_AGENT = 'cicadel-docs-link-check/1.0 (+https://cicadel.dev/)'
URL = re.compile(r'https?://[^\s<>"\'`)\]]+')


class Links(HTMLParser):
    def __init__(self):
        super().__init__()
        self.urls = []

    def handle_starttag(self, tag, attrs):
        for name, value in attrs:
            if name in ('href', 'src', 'content') and value and value.startswith(('http://', 'https://')):
                self.urls.append(value)


def collect():
    found = defaultdict(set)
    for page in PUBLIC.rglob('*.html'):
        parser = Links()
        parser.feed(page.read_text())
        for url in parser.urls:
            found[url].add(page)
    for export in [*PUBLIC.rglob('*.md'), *PUBLIC.rglob('llms*.txt')]:
        # Links in prose and link targets; literal code samples are not links.
        text = re.sub(r'^```[^\n]*\n.*?^```[^\n]*$', '', export.read_text(), flags=re.M | re.S)
        for url in re.findall(r'\]\((https?://[^\s)]+)\)', text):
            found[url].add(export)
    return found


def docs_url_ok(url):
    path = unquote(urlsplit(url).path).lstrip('/')
    target = PUBLIC / path
    if target.is_dir() or not path:
        target /= 'index.html'
    return target.is_file()


def git(*args):
    return subprocess.run(['git', *args], cwd=ROOT, capture_output=True, text=True)


def repo_url_ok(url):
    parts = urlsplit(url)
    rest = parts.path[len('/cicadalabsmv/cicadel'):].rstrip('/')  # owner/name are case-insensitive
    if rest in REPO_PAGES:
        return True
    run = re.fullmatch(r'/actions/runs/(\d+)', rest)
    if run:
        # Workflow runs exist only on GitHub; ask the authenticated API.
        try:
            result = subprocess.run(['gh', 'api', f'repos/cicadalabsmv/cicadel/actions/runs/{run.group(1)}', '--jq', '.id'],
                                    capture_output=True, text=True, timeout=30)
        except (FileNotFoundError, subprocess.TimeoutExpired):
            return None  # cannot verify here
        if result.returncode == 0:
            return True
        return None if 'auth' in result.stderr.lower() else False
    match = re.fullmatch(r'/(blob|tree|raw)/([^/]+)/(.+)', rest)
    if not match:
        return False
    kind, ref, path = match.group(1), match.group(2), unquote(match.group(3))
    if ref == 'main':
        # Published together with this tree: the file must be here and tracked
        # (or staged) so the push contains it.
        tracked = git('ls-files', '--error-unmatch', '--', path).returncode == 0
        exists = (ROOT / path).is_dir() if kind == 'tree' else (ROOT / path).is_file()
        return exists and (tracked or kind == 'tree')
    spec = f'{ref}:{path}'
    return git('cat-file', '-e', spec).returncode == 0


def fetch(url):
    """Return ('ok'|'broken'|'warn', detail)."""
    last = 'no response'
    for method in ('HEAD', 'GET'):
        request = urllib.request.Request(url, method=method, headers={'User-Agent': USER_AGENT, 'Accept': '*/*'})
        try:
            with urllib.request.urlopen(request, timeout=20) as response:
                return 'ok', str(response.status)
        except urllib.error.HTTPError as error:
            if error.code in (404, 410):
                if method == 'GET':
                    return 'broken', f'HTTP {error.code}'
                last = f'HTTP {error.code}'
                continue  # some servers reject HEAD; confirm with GET
            if error.code in (405, 501) and method == 'HEAD':
                continue
            last = f'HTTP {error.code}'
            if method == 'GET':
                return 'warn', last
        except urllib.error.URLError as error:
            reason = str(error.reason)
            if any(s in reason for s in ('Name or service not known', 'nodename nor servname', 'Connection refused', 'No address')):
                return 'broken', reason
            last = reason
        except (TimeoutError, OSError) as error:
            last = str(error) or type(error).__name__
    return 'warn', last


def main():
    offline = '--offline' in sys.argv
    if not (PUBLIC / 'index.json').exists():
        raise SystemExit('Build the site first: npm run build')
    found = collect()
    broken, warnings = {}, {}
    external = []
    for url in found:
        host = urlsplit(url).hostname or ''
        if host == DOCS_HOST:
            if not docs_url_ok(url):
                broken[url] = 'no such page in the built site'
        elif url.split('://', 1)[1].lower().rstrip('/').startswith(REPO):
            ok = repo_url_ok(url)
            if ok is None:
                warnings[url] = 'needs GitHub authentication (gh) to verify'
            elif not ok:
                broken[url] = 'not in the repository at that ref'
        else:
            external.append(url)
    if not offline:
        with concurrent.futures.ThreadPoolExecutor(max_workers=12) as pool:
            for url, (state, detail) in zip(external, pool.map(fetch, external)):
                if state == 'broken':
                    broken[url] = detail
                elif state == 'warn':
                    warnings[url] = detail
    # Frozen releases cannot change: only warn when every linking page is one.
    frozen = re.compile(r'^en/(?!dev/)[^/]+/')
    for url in list(broken):
        pages = [str(p.relative_to(PUBLIC)) for p in found[url]]
        if pages and all(frozen.match(p) for p in pages) and '/blob/main/' not in url:
            warnings[url] = broken.pop(url) + ' (frozen release; fix in dev)'
    for url, detail in sorted(warnings.items()):
        print(f'warning: {url}: {detail} (not counted as broken)')
    for url, detail in sorted(broken.items()):
        pages = sorted(str(p.relative_to(PUBLIC)) for p in found[url])
        shown = ', '.join(pages[:3]) + (f' and {len(pages) - 3} more' if len(pages) > 3 else '')
        print(f'BROKEN: {url}: {detail}\n  linked from {shown}')
    checked = len(found) - (len(external) if offline else 0)
    print(f'Checked {checked} of {len(found)} unique URLs'
          f'{" (external sites skipped)" if offline else ""}: {len(broken)} broken, {len(warnings)} warnings.')
    if broken:
        raise SystemExit(1)


if __name__ == '__main__':
    main()
