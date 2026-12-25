"""Build and verify the docs, then publish to cicadel.dev unless --verify-only is set."""
import argparse
import os
import shutil
import subprocess
import sys
from pathlib import Path

SITE = Path(__file__).resolve().parents[1]
ROOT = SITE.parent


def run(cmd, *, cwd=SITE, env=None, step=None):
    if step:
        print(f'\n==> {step}', flush=True)
    print('$ ' + ' '.join(str(part) for part in cmd), flush=True)
    subprocess.run(cmd, cwd=cwd, env=env, check=True)


def check_prerequisites():
    hugo = os.environ.get('HUGO', 'hugo')
    missing = []
    for name, binary in [('hugo', hugo), ('node', 'node'), ('npm', 'npm'), ('npx', 'npx'), ('git', 'git')]:
        if shutil.which(binary) is None:
            missing.append(f'{name} ({binary})')
    if missing:
        raise SystemExit('Missing required tools: ' + ', '.join(missing))
    if not (SITE / 'node_modules').is_dir():
        run(['npm', 'ci'], cwd=SITE, step='Install website Node dependencies')


def print_checkout_summary():
    branch = subprocess.check_output(['git', 'rev-parse', '--abbrev-ref', 'HEAD'], cwd=ROOT, text=True).strip()
    head = subprocess.check_output(['git', 'rev-parse', '--short', 'HEAD'], cwd=ROOT, text=True).strip()
    dirty = subprocess.check_output(['git', 'status', '--porcelain', '--untracked-files=no'], cwd=ROOT, text=True).strip()
    state = 'dirty tracked files' if dirty else 'clean tracked tree'
    print(f'Checkout: branch={branch} head={head} ({state})', flush=True)


def build_and_verify(*, offline=False, skip_examples=False):
    if not skip_examples:
        run([sys.executable, 'website/scripts/test-examples.py'], cwd=ROOT, step='Verify documented Go/templ examples')
    run([sys.executable, 'scripts/build.py'], cwd=SITE, step='Build static site and LLM exports')
    run([sys.executable, 'scripts/check.py'], cwd=SITE, step='Check internal links, fragments, search, and LLM exports')
    run([sys.executable, 'scripts/test-check-urls.py'], cwd=SITE, step='Run URL checker self-tests')
    url_cmd = [sys.executable, 'scripts/check-urls.py']
    if offline:
        url_cmd.append('--offline')
    run(url_cmd, cwd=SITE, step='Check absolute and repository URLs')
    run([sys.executable, 'scripts/test-versions.py'], cwd=SITE, step='Verify frozen release version isolation')
    for script in ('app', 'theme', 'cicada'):
        run(['node', '--check', f'static/{script}.js'])
    run(['node', 'scripts/test-search.cjs'], step='Check client interactions')
    run(['npx', 'wrangler', 'deploy', '--dry-run'], step='Dry-run cicadel.dev deployment')


def main():
    parser = argparse.ArgumentParser(description='Build, verify, and publish the Cicadel documentation site locally.')
    parser.add_argument('--verify-only', '--dry-run', action='store_true', dest='verify_only',
                        help='Build and run all verification checks without deploying.')
    parser.add_argument('--offline', action='store_true',
                        help='Pass --offline to check-urls.py (skips external HTTP requests).')
    parser.add_argument('--skip-examples', action='store_true',
                        help='Skip website/scripts/test-examples.py (faster iteration on prose/theme).')
    parser.add_argument('--skip-live-check', action='store_true',
                        help='Skip post-deploy live verification via check-live.py.')
    args = parser.parse_args()

    check_prerequisites()
    print_checkout_summary()
    build_and_verify(offline=args.offline, skip_examples=args.skip_examples)

    if args.verify_only:
        print('\nDocumentation build and verification passed (--verify-only; skipped deploy).')
        return

    if not os.environ.get('CLOUDFLARE_ACCOUNT_ID'):
        raise SystemExit('Set CLOUDFLARE_ACCOUNT_ID for the cicadel.dev account.')
    run(['npx', 'wrangler', 'deploy'], step='Deploy cicadel.dev')
    if not args.skip_live_check:
        run([sys.executable, 'scripts/check-live.py'], step='Verify cicadel.dev')

    print('\nLocal documentation publish completed.')


if __name__ == '__main__':
    main()
