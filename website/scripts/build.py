"""Build HTML and complete LLM-readable documentation from versioned sources."""
import json
import os
import posixpath
import re
import shutil
import subprocess
from pathlib import Path

SITE = Path(__file__).resolve().parents[1]
ROOT = SITE.parent
BASE = 'https://cicadel.dev'
versions = json.loads((SITE / 'versions.json').read_text())
content = SITE / 'content'
public = SITE / 'public'
diagrams = SITE / 'assets' / 'diagrams'
shutil.rmtree(diagrams, ignore_errors=True)
shutil.rmtree(content, ignore_errors=True)
shutil.rmtree(public, ignore_errors=True)
exports = {}
version_navigation = {}


def write(path, title, body, **params):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(dict(title=title, **params)) + '\n\n' + body)


def read(source, ref):
    if ref:
        return subprocess.check_output(['git', 'show', ref + ':' + source], cwd=ROOT, text=True)
    return (ROOT / source).read_text()


SOURCE_FOLDERS = ('docs', 'contrib', 'examples')
SOURCE_PREFIXES = tuple(folder + '/' for folder in SOURCE_FOLDERS)
ROOT_SOURCES = ('README.md', 'CHANGELOG.md', 'SECURITY.md', 'website/README.md')


def documentation_sources(ref):
    if ref:
        files = subprocess.check_output(['git', 'ls-tree', '-r', '--name-only', ref], cwd=ROOT, text=True).splitlines()
    else:
        files = [str(p.relative_to(ROOT)) for folder in SOURCE_FOLDERS for p in (ROOT / folder).rglob('*.md')]
        files += [p for p in ROOT_SOURCES if (ROOT / p).is_file()]
    return sorted({p for p in files if p.endswith('.md') and (p.startswith(SOURCE_PREFIXES) or p in ROOT_SOURCES)})


_directories = {}


def is_directory(path, ref):
    """Whether a repository path is a directory at ref (or in the working tree)."""
    key = (path, ref)
    if key not in _directories:
        if ref:
            kind = subprocess.run(['git', 'cat-file', '-t', f'{ref}:{path}'], cwd=ROOT, capture_output=True, text=True).stdout.strip()
            _directories[key] = kind == 'tree'
        else:
            _directories[key] = (ROOT / path).is_dir()
    return _directories[key]


def rewrite_links(text, source, routes, ref, images='keep'):
    def image(match):
        alt, dest = match.groups()
        # Site assets need an absolute URL in standalone Markdown exports.
        if images == 'source' and dest.startswith('/') and not dest.startswith('//'):
            return '![' + alt + '](' + BASE + dest + ')'
        if images == 'keep' or re.match(r'^[a-zA-Z][a-zA-Z0-9+.-]*:', dest) or dest.startswith('/'):
            return match.group(0)
        # Markdown exports link diagrams to their source file.
        target = posixpath.normpath(posixpath.join(posixpath.dirname(source), dest))
        return '![' + alt + '](https://github.com/cicadalabsmv/cicadel/blob/' + (ref or 'main') + '/' + target + ')'

    def link(match):
        label, dest = match.groups()
        if re.match(r'^[a-zA-Z][a-zA-Z0-9+.-]*:', dest) or dest.startswith(('#', '/')):
            return match.group(0)
        path, sep, anchor = dest.partition('#')
        target = posixpath.normpath(posixpath.join(posixpath.dirname(source), path))
        url = routes.get(target) or 'https://github.com/cicadalabsmv/cicadel/' + ('tree/' if is_directory(target, ref) else 'blob/') + (ref or 'main') + '/' + target
        return '[' + label + '](' + url + (sep + anchor if sep else '') + ')'
    # Leave literal examples in fenced code blocks untouched.
    blocks = re.split(r'(^```[^\n]*\n.*?^```[^\n]*$)', text, flags=re.M | re.S)
    def prose(block):
        # A link that starts inside inline code is literal text; a link whose
        # label merely contains code is still a link.
        code = [m.span() for m in re.finditer(r'`+[^`\n]*`+', block)]
        def outside(handler):
            def apply(match):
                if any(start < match.start() < end for start, end in code):
                    return match.group(0)
                return handler(match)
            return apply
        block = re.sub(r'!\[([^\]]*)\]\(([^\s)]+)\)', outside(image), block)
        code = [m.span() for m in re.finditer(r'`+[^`\n]*`+', block)]
        return re.sub(r'(?<!!)\[([^\]]+)\]\(([^\s)]+)\)', outside(link), block)
    return ''.join(block if i % 2 else prose(block) for i, block in enumerate(blocks))


write(content / '_index.md', 'Cicadel documentation', '[Open development documentation](/en/dev/).')
for version in versions:
    name, ref = version['name'], version['ref']
    if not re.fullmatch(r'dev|[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[a-zA-Z0-9.]+)?', name):
        raise ValueError('Invalid version name')
    if name != 'dev' and not re.fullmatch(r'[0-9a-f]{40}', ref or ''):
        raise ValueError('Release versions require immutable 40-character commit SHAs')
    nav = json.loads(read('website/data/navigation.json', ref))
    # Hugo lowercases paths; normalize before building HTML and Markdown links.
    for group in nav:
        group['slug'] = group['slug'].lower()
        for page in group['pages']:
            page['slug'] = page['slug'].lower()
    for group in nav:
        group.setdefault('audience', 'framework' if group['slug'] == 'internals' else 'application')
    version_navigation[name] = nav
    prefix = '/en/' + name + '/'
    sources = documentation_sources(ref)
    routes = {p['source']: prefix + g['slug'] + '/' + p['slug'] + '/' for g in nav for p in g['pages']}
    md_routes = {source: BASE + routes[source] + 'index.md' if source in routes else BASE + prefix + 'sources/' + source for source in sources}
    html_routes = {**md_routes, **routes}
    app_sources = {p['source'] for g in nav if g['audience'] == 'application' for p in g['pages']}
    try:
        app_sources.update(json.loads(read('website/data/application-sources.json', ref)))
    except (FileNotFoundError, subprocess.CalledProcessError):
        pass  # Older releases did not have a supplemental application manifest.
    if not app_sources.issubset(sources):
        raise ValueError('Application manifest references missing documentation')
    def version_text(source):
        return read(source, ref).replace(BASE + '/en/dev/', BASE + prefix)
    titles = {}
    for source in sources:
        text = version_text(source)
        heading = re.search(r'^# (.+)$', text, flags=re.M)
        titles[source] = heading.group(1) if heading else source
        exports[md_routes[source].removeprefix(BASE)] = rewrite_links(text, source, md_routes, ref, images='source')
    write(content / 'en' / name / '_index.md', 'Cicadel documentation', '', version=name, overview=True)
    # Diagrams are inlined by the image render hook, so they follow the theme.
    for diagram in [p for p in (subprocess.check_output(['git', 'ls-tree', '-r', '--name-only', ref, 'docs/diagrams'], cwd=ROOT, text=True).splitlines() if ref else [str(p.relative_to(ROOT)) for p in (ROOT / 'docs/diagrams').glob('*.svg')]) if p.endswith('.svg')]:
        target = diagrams / name / posixpath.basename(diagram)
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(read(diagram, ref))
    overview = [f'# Cicadel application documentation ({name})', '', 'Build applications with Cicadel.', '']
    for group in nav:
        folder = content / 'en' / name / group['slug']
        write(folder / '_index.md', group['title'], group['description'], version=name, audience=group['audience'])
        section = ['# ' + group['title'], '', group['description'], '']
        for page in group['pages']:
            source = page['source']
            text = re.sub(r'^# .+\n', '', version_text(source), count=1)
            write(folder / (page['slug'] + '.md'), page['title'], rewrite_links(text, source, html_routes, ref), version=name, source=source, sourceRef=ref or 'main', group=group['title'], audience=group['audience'])
            section.append(f"- [{page['title']}]({md_routes[source]}): Source: `{source}`.")
        exports[prefix + group['slug'] + '/index.md'] = '\n'.join(section) + '\n'
        if group['audience'] == 'application':
            overview += ['## ' + group['title'], '', *section[4:], '']
    exports[prefix + 'index.md'] = '\n'.join(overview) + '\n'
    for audience in ('application', 'framework'):
        selected = [source for source in sources if (source in app_sources) == (audience == 'application')]
        output_prefix = prefix if audience == 'application' else prefix + 'framework/'
        purpose = 'Build applications using Cicadel. Start with the tutorial and fetch individual Markdown guides as needed.' if audience == 'application' else 'Framework philosophy, implementation reports and contributor material. This is separate from the application-development guides.'
        index = [f'# Cicadel {name} {audience} documentation', '', '> ' + purpose, '',
                 f'Version: **{name}**. ' + ('Development APIs may change.' if name == 'dev' else f'Sources are frozen at `{ref}`.'), '',
                 '## Full bundle', '', f'- [Complete {audience} documentation]({BASE}{output_prefix}llms-full.txt): All documents in this audience.', '']
        included = set()
        for group in nav:
            if group['audience'] != audience:
                continue
            index += ['## ' + group['title'], '']
            for page in group['pages']:
                source = page['source']
                index.append(f"- [{page['title']}]({md_routes[source]}): Source: `{source}`.")
                included.add(source)
            index.append('')
        extra = [source for source in selected if source not in included]
        if extra:
            index += ['## Additional references', '']
            index += [f'- [{titles[source]}]({md_routes[source]}): Source: `{source}`.' for source in extra]
        if audience == 'application':
            index += ['', '## Separate framework material', '', f'- [Framework index]({BASE}{prefix}framework/llms.txt): Read only for framework design or contribution work.']
        else:
            index += ['', '## Application development', '', f'- [Application index]({BASE}{prefix}llms.txt): Guides for building applications using Cicadel.']
        exports[output_prefix + 'llms.txt'] = '\n'.join(index) + '\n'
        bundle = [f'# Cicadel {name}: complete {audience} documentation', '', purpose, '', f'Source: {ref or "development checkout"}.', '']
        for source in selected:
            bundle += ['---', '', f'Source: `{source}`', f'Markdown: {md_routes[source]}', '', exports[md_routes[source].removeprefix(BASE)], '']
        exports[output_prefix + 'llms-full.txt'] = '\n'.join(bundle)
        exports[output_prefix + 'llms-manifest.json'] = json.dumps([{'source': source, 'url': md_routes[source]} for source in selected], indent=2) + '\n'

exports['/llms.txt'] = exports['/en/dev/llms.txt'] + '\n## Documentation versions\n\n' + '\n'.join(f'- [{v["name"]}]({BASE}/en/{v["name"]}/llms.txt): Documentation index for {v["name"]}.' for v in versions) + '\n'
exports['/llms-full.txt'] = exports['/en/dev/llms-full.txt']
(SITE / 'data/versions.json').write_text(json.dumps(versions))
(SITE / 'data/navigation_versions.json').write_text(json.dumps(version_navigation))
subprocess.run([os.environ.get('HUGO', 'hugo'), '--source', str(SITE), '--minify', '--panicOnWarning'], check=True)
for url, text in exports.items():
    path = public / url.lstrip('/')
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
print(f'Exported {len(exports)} Markdown, LLM index, bundle and manifest files.')
