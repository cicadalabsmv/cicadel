"""Verify deployed LLM resources using a plain non-browser HTTP client."""
import argparse
import concurrent.futures
import json
import re
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import urlsplit

PUBLIC = Path(__file__).resolve().parents[1] / 'public'
parser = argparse.ArgumentParser(description='Verify live documentation resources against website/public.')
parser.add_argument('--base', default='https://cicadel.dev', help='Base URL to verify (default: https://cicadel.dev).')
BASE = parser.parse_args().base.rstrip('/')

# Cloudflare injects optional zone-level scripts (Web Analytics beacon and
# Bot Fight Mode JS detection) into HTML responses before </body>.
CF_EDGE_SCRIPTS = re.compile(
    rb'(?:'
    rb'<script[^>]*src="https://static\.cloudflareinsights\.com/beacon\.min\.js[^"]*"[^>]*></script>\s*'
    rb'|<script>\(function\(\)\{[^<]*/cdn-cgi/challenge-platform/scripts/jsd/main\.js[^<]*</script>\s*'
    rb')+(?=</body>)'
)
manifest = []
paths = ['/llms.txt', '/llms-full.txt']
for file in (PUBLIC / 'en').rglob('llms-manifest.json'):
    manifest.extend(json.loads(file.read_text()))
    prefix = '/' + str(file.parent.relative_to(PUBLIC)) + '/'
    paths.extend(prefix + name for name in ('llms.txt', 'llms-full.txt', 'llms-manifest.json'))
paths += [urlsplit(entry['url']).path for entry in manifest]
paths += ['/style.css', '/home.css', '/syntax.css', '/review.js', '/favicon.svg', '/alpine.svg', '/theme.js', '/app.js', '/index.json', '/en/dev/intro/tutorial/index.html', '/en/dev/intro/ai/index.html', '/en/dev/howto/htmx/index.html']
paths += ['/fonts/' + path.name for path in (PUBLIC / 'fonts').glob('*.woff2')]


def check(path):
    # No browser user-agent, cookies, JavaScript or challenge solver.
    with urllib.request.urlopen(BASE + (path.removesuffix('index.html') if path.endswith('/index.html') else path), timeout=30) as response:
        assert response.status == 200, path
        body = response.read()
        if path.endswith('.html'):
            body = CF_EDGE_SCRIPTS.sub(b'', body)
        assert body == (PUBLIC / path.lstrip('/')).read_bytes(), path
        if path.endswith('.md'):
            assert response.headers.get_content_type() == 'text/markdown', path
        if path.endswith('.txt'):
            assert response.headers.get_content_type() == 'text/plain', path
        assert 'describedby' in response.headers.get('Link', ''), path


with concurrent.futures.ThreadPoolExecutor(max_workers=12) as pool:
    list(pool.map(check, paths))
print(f'Plain HTTP clients can read all {len(manifest)} documentation sources; {len(paths)} live resources match the build.')
with urllib.request.urlopen(BASE + '/', timeout=30) as response:
    assert response.url == BASE + '/en/dev/'
    body = CF_EDGE_SCRIPTS.sub(b'', response.read())
    assert body == (PUBLIC / 'en/dev/index.html').read_bytes()
    html = body.decode()
    assert 'text/markdown' in html and 'describedby' in html
    assert 'class="sidebar"' in html or 'class=sidebar' in html
try:
    urllib.request.urlopen(BASE + '/not-a-document', timeout=30)
except urllib.error.HTTPError as error:
    assert error.code == 404
else:
    raise AssertionError('Missing page did not return 404')
print('Root redirect, HTML discovery and missing-page behavior passed.')
