"""Prove check-urls.py flags broken URLs and accepts good ones, without network access."""
import os
import subprocess
import sys
import tempfile
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / 'check-urls.py'
REPO = 'https://github.com/cicadalabsmv/cicadel'
HEAD = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=SCRIPT.parents[2], text=True).strip()


def page(path, *links):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text('<!doctype html><html><body>' + ''.join(f'<a href="{l}">x</a>' for l in links) + '</body></html>')


with tempfile.TemporaryDirectory(prefix='cicadel-url-check-') as tmp:
    public = Path(tmp)
    (public / 'index.json').write_text('[]')
    page(public / 'en/dev/guide/index.html',
         'https://cicadel.dev/en/dev/guide/',            # exists
         'https://cicadel.dev/en/dev/missing/',           # broken: no such page
         f'{REPO}/blob/main/README.md',                            # tracked at main
         f'{REPO}/tree/main/docs',                                 # directory at main
         f'{REPO}/blob/main/no-such-file.go',                      # broken: not in tree
         f'{REPO}/blob/{HEAD}/README.md',                          # exists at commit
         f'{REPO}/blob/{HEAD}/no-such-file.go',                    # broken: not at commit
         f'{REPO}/issues',                                         # known repository page
         'https://example.invalid/external')                       # external, skipped offline
    page(public / 'en/9.9.9/old/index.html',
         f'{REPO}/blob/{HEAD}/frozen-only-missing.go')             # frozen release only: warning
    result = subprocess.run([sys.executable, str(SCRIPT), '--offline'], capture_output=True, text=True,
                            env={**os.environ, 'CICADEL_DOCS_PUBLIC': str(public)})
    out = result.stdout
    assert result.returncode == 1, out
    expected_broken = ['/en/dev/missing/', 'blob/main/no-such-file.go', f'blob/{HEAD}/no-such-file.go']
    for fragment in expected_broken:
        assert any(line.startswith('BROKEN:') and fragment in line for line in out.splitlines()), (fragment, out)
    assert out.count('BROKEN:') == len(expected_broken), out
    assert any(l.startswith('warning:') and 'frozen-only-missing.go' in l and 'frozen release' in l for l in out.splitlines()), out
    for good in ('/en/dev/guide/', 'blob/main/README.md', 'tree/main/docs', f'blob/{HEAD}/README.md', '/issues'):
        assert not any(good in l for l in out.splitlines() if l.startswith(('BROKEN:', 'warning:'))), (good, out)
    print('check-urls flags missing pages, missing repository files at main and at a commit, '
          'downgrades frozen-release links to warnings, and accepts good links.')
