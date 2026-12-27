"""Exercise release isolation using a real Git snapshot and Cicadel static build."""
import json, os, shutil, subprocess, tempfile
from pathlib import Path
site = Path(__file__).resolve().parents[1]
root = site.parent
with tempfile.TemporaryDirectory(prefix='cicadel-docs-versions-') as tmp:
    tmp_path = Path(tmp)
    fixture = tmp_path / 'repo'
    fixture.mkdir()
    site_bin = tmp_path / 'cicadel-website'
    subprocess.run(['go', 'build', '-o', str(site_bin), '.'], cwd=site, check=True)
    shutil.copytree(site, fixture / 'website', ignore=shutil.ignore_patterns('node_modules', 'public', '.wrangler', '__pycache__', '.cicadel-site.db*'))
    # Start the fixture from dev only; real registered releases refer to commits it lacks.
    (fixture / 'website/versions.json').write_text(json.dumps([{'name': 'dev', 'ref': None}], indent=2) + '\n')
    nav = json.loads((site / 'data/navigation.json').read_text())
    for group in nav:
        for page in group['pages']:
            dest = fixture / page['source']; dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / page['source'], dest)
    for folder in ('docs', 'contrib', 'examples'):
        for source in (root / folder).rglob('*.md'):
            dest = fixture / source.relative_to(root)
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, dest)
    # Diagrams are documentation sources inlined by the theme.
    shutil.copytree(root / 'docs/diagrams', fixture / 'docs/diagrams', dirs_exist_ok=True)
    for name in ('README.md', 'SECURITY.md'):
        shutil.copyfile(root / name, fixture / name)
    extra = fixture / 'docs/reference/forms.md'
    original = extra.read_text()
    examples = '\n\n[Guide](../tutorial.md)\n\n```md\n[Literal example](../tutorial.md)\n```\n'
    extra.write_text(original + '\n\nFrozen supplemental documentation.' + examples)
    app_manifest = fixture / 'website/data/application-sources.json'
    app_sources = json.loads(app_manifest.read_text())
    env = dict(os.environ, GIT_AUTHOR_NAME='Docs test', GIT_AUTHOR_EMAIL='docs@example.invalid', GIT_COMMITTER_NAME='Docs test', GIT_COMMITTER_EMAIL='docs@example.invalid')
    def git(*args):
        return subprocess.check_output(['git', *args], cwd=fixture, env=env, text=True).strip()
    git('init', '-q'); git('add', '.'); git('commit', '-qm', 'Release fixture'); git('tag', 'v0.1.0')
    subprocess.run(['python3', 'website/scripts/add-version.py', 'v0.1.0'], cwd=fixture, check=True)
    source = fixture / nav[0]['pages'][0]['source']
    source.write_text(source.read_text() + '\n\nDevelopment-only verification marker.\n')
    extra.write_text(original + '\n\nDevelopment supplemental documentation.' + examples)
    (fixture / 'docs/new-dev-guide.md').write_text('# New guide\n\nOnly available in dev.\n')
    app_manifest.write_text(json.dumps(app_sources + ['docs/new-dev-guide.md']))
    nav[0]['pages'][0]['title'] = 'Development-only title'
    (fixture / 'website/data/navigation.json').write_text(json.dumps(nav))
    build_env = dict(os.environ, CICADEL_WEBSITE_BIN=str(site_bin))
    subprocess.run(['python3', 'website/scripts/build.py'], cwd=fixture, env=build_env, check=True)
    subprocess.run(['python3', 'website/scripts/check.py'], cwd=fixture, check=True)
    public = fixture / 'website/public/en'
    for version, expected in [('dev', True), ('0.1.0', False)]:
        html = (public / version / 'intro/tutorial/index.html').read_text()
        assert ('Development-only verification marker' in html) == expected
        assert ('Development-only title' in html) == expected
        markdown = (public / version / 'intro/tutorial/index.md').read_text()
        bundle = (public / version / 'llms-full.txt').read_text()
        assert ('Development-only verification marker' in markdown) == expected
        assert ('Development-only verification marker' in bundle) == expected
        extra_md = (public / version / 'sources/docs/reference/forms.md').read_text()
        assert ('Development supplemental documentation' in extra_md) == expected
        assert ('Frozen supplemental documentation' in extra_md) != expected
        assert extra_md in bundle
        assert f'/en/{version}/intro/tutorial/index.md' in extra_md
        assert '[Literal example](../tutorial.md)' in extra_md
        index = (public / version / 'llms.txt').read_text()
        framework = (public / version / 'framework/llms.txt').read_text()
        assert 'sources/docs/reference/forms.md' in index
        assert 'sources/docs/reference/forms.md' not in framework
        assert 'sources/docs/internals/cache-implementation.md' in framework
        assert 'sources/docs/internals/cache-implementation.md' not in index
        agent = (public / version / 'intro/ai/index.md').read_text()
        assert f'https://cicadel.dev/en/{version}/llms.txt' in agent
        if not expected: assert '/en/dev/llms.txt' not in agent
        assert ('sources/docs/new-dev-guide.md' in index) == expected
    assert (fixture / 'website/public/llms-full.txt').read_text() == (public / 'dev/llms-full.txt').read_text()
    duplicate = subprocess.run(['python3', 'website/scripts/add-version.py', 'v0.1.0'], cwd=fixture, capture_output=True)
    assert duplicate.returncode != 0
print('Release source and navigation remain frozen; dev updates independently; duplicate versions are rejected.')
