"""Build HTML and complete LLM-readable documentation using the Cicadel static site app."""
import os
import subprocess
from pathlib import Path

SITE = Path(__file__).resolve().parents[1]
ROOT = SITE.parent
PUBLIC = SITE / 'public'


def main():
    binary = os.environ.get('CICADEL_WEBSITE_BIN')
    args = [
        'staticsite:build',
        '--repo-root', str(ROOT),
        '--website-dir', str(SITE),
        '--out', str(PUBLIC),
    ]
    if binary:
        cmd = [binary, *args]
    else:
        cmd = ['go', 'run', '.', *args]
    subprocess.run(cmd, cwd=SITE, check=True)


if __name__ == '__main__':
    main()
