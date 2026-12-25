"""Register an existing release tag without changing previously frozen versions."""
import json, re, subprocess, sys
from pathlib import Path
site = Path(__file__).resolve().parents[1]
if len(sys.argv) != 2 or not re.fullmatch(r'v\d+\.\d+\.\d+(?:-[A-Za-z0-9.]+)?', sys.argv[1]):
    raise SystemExit('Usage: python3 website/scripts/add-version.py vX.Y.Z')
tag = sys.argv[1]
sha = subprocess.check_output(['git', 'rev-parse', '--verify', 'refs/tags/' + tag + '^{commit}'], cwd=site.parent, text=True).strip()
subprocess.run(['git', 'cat-file', '-e', sha + ':website/data/navigation.json'], cwd=site.parent, check=True)
p = site / 'versions.json'
versions = json.loads(p.read_text())
if any(v['name'] == tag[1:] for v in versions): raise SystemExit('Version already registered; frozen versions cannot be replaced.')
versions.insert(1, dict(name=tag[1:], ref=sha))
p.write_text(json.dumps(versions, indent=2) + '\n')
print('Registered', tag, 'at', sha)
