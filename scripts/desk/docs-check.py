#!/usr/bin/env python3
"""Build the source-edition docs without opening devices or starting a guest."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
FENCES = re.compile(r'^```([^\n]*)\n(.*?)^```\s*$', re.M | re.S)
# These programs start kernel devices. Compile them; never execute their main.
PROGRAMS = {'site/content/_index.md:1', 'site/content/go-ublk/getting-started.md:3'}
EXAMPLES = ['ublk-chown', 'ublk-loop', 'ublk-mem', 'ublk-snapshot']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', required=True)
    parser.add_argument('--hugo', default='hugo')
    args = parser.parse_args()
    output = Path(args.output).resolve()
    if output == ROOT or ROOT in output.parents:
        parser.error('output must be outside the source checkout')
    output.mkdir(parents=True, exist_ok=True)
    out = Path(tempfile.mkdtemp(prefix='docs-', dir=output))
    print('Documentation artifacts: ' + str(out), flush=True)
    lock = json.loads((ROOT / 'scripts/desk/toolchain.json').read_text())
    env = dict(os.environ, CGO_ENABLED='0', GOTOOLCHAIN='local')
    # Keep build locks/resources and Go temporaries outside the checkout.
    env['TMPDIR'] = str(out / 'tmp')
    Path(env['TMPDIR']).mkdir()
    env['HUGO_CACHEDIR'] = str(out / 'hugo-cache')
    env['HUGO_RESOURCEDIR'] = str(out / 'resources')
    hugo = shutil.which(args.hugo)
    if not hugo:
        raise RuntimeError('Hugo ' + lock['hugo'] + ' required; pass HUGO=/path/to/hugo')
    hugo = str(Path(hugo).resolve())
    count = 0

    def run(command):
        nonlocal count
        count += 1
        log = out / f'{count:02d}.log'
        print('+ ' + ' '.join(str(x) for x in command), flush=True)
        # All potentially expensive subprocesses receive the required niceness.
        with log.open('w') as stream:
            result = subprocess.run(['nice', '-n', '10', *map(str, command)], cwd=ROOT,
                                    env=env, stdout=stream, stderr=subprocess.STDOUT)
        contents = log.read_text()
        print(contents, end='', flush=True)
        if result.returncode:
            raise RuntimeError(f'command exited {result.returncode}; see {log}')
        return contents

    version = run(['go', 'version'])
    if version.split()[2] != lock['go']:
        raise RuntimeError(f"Go {lock['go']} required; got {version.strip()}")
    if sys.version.split()[0] != lock['python']:
        raise RuntimeError(f"Python {lock['python']} required; got {sys.version.split()[0]}")
    hv = run([hugo, 'version'])
    if not re.search(r'\bv' + re.escape(lock['hugo']) + r'(?:[-+\s]|$)', hv):
        raise RuntimeError(f"Hugo {lock['hugo']} required; got {hv.strip()}")
    gomod = (ROOT / 'go.mod').read_text()
    if f'module {lock["module"]}' not in gomod or f'golang.org/x/sys {lock["x_sys"]}' not in gomod:
        raise RuntimeError('go.mod differs from the documented dependency lock')
    run(['go', 'mod', 'verify'])
    (out / 'bin').mkdir()
    actual = sorted(p.name for p in (ROOT / 'examples').iterdir()
                    if p.is_dir() and any(p.glob('*.go')))
    if actual != sorted(EXAMPLES):
        raise RuntimeError('example program inventory changed; audit safe execution coverage')
    for name in EXAMPLES:
        run(['go', 'build', '-p', '2', '-trimpath', '-o', out / 'bin' / name, './examples/' + name])
    run(['go', 'test', '-p', '2', '-count=1', '-v', './examples/ublk-loop',
         './examples/ublk-mem', './examples/ublk-snapshot'])
    # The flags below enter the pre-existing device-free branch before device setup.
    run([out / 'bin/ublk-mem', '--demo', '--demo-dir=' + str(out / 'compression')])
    run([out / 'bin/ublk-snapshot', '-out', out / 'snapshots'])
    inventory = []
    seen = set()
    snippets = out / 'snippets'
    snippets.mkdir()
    for page in sorted((ROOT / 'site/content').rglob('*.md')):
        for index, match in enumerate(FENCES.finditer(page.read_text()), 1):
            lang, source = match[1].strip(), match[2]
            key = page.relative_to(ROOT).as_posix() + ':' + str(index)
            row = {'id': key, 'language': lang, 'sha256': hashlib.sha256(source.encode()).hexdigest(),
                   'compiled': False, 'executed': False, 'coverage': 'context or declarative excerpt'}
            if lang == 'go' and re.search(r'^package main\s*$', source, re.M):
                if key not in PROGRAMS:
                    raise RuntimeError('new complete Go program requires explicit safety audit: ' + key)
                seen.add(key)
                src = snippets / ('program-' + str(len(seen)) + '.go')
                src.write_text(source)
                run(['go', 'build', '-p', '2', '-o', src.with_suffix(''), src])
                row.update(compiled=True, coverage='compiled only; main creates kernel devices')
            elif lang in ('sh', 'bash'):
                src = snippets / ('shell-' + str(len(inventory)) + '.sh')
                src.write_text(source)
                run(['bash', '-n', src])
                row['coverage'] = 'syntax only; operational recipe not executed'
            inventory.append(row)
    if seen != PROGRAMS:
        raise RuntimeError('complete Go program inventory changed; audit documentation snippets')
    (out / 'snippet-inventory.json').write_text(json.dumps(inventory, indent=2) + '\n')
    print(f'Inventoried {len(inventory)} fences; {len(seen)} complete Go programs compiled; '
          'contextual snippets and device entry points remain unexecuted.', flush=True)
    run([hugo, '--source', 'site', '--destination', out / 'site',
         '--noBuildLock', '--minify', '--panicOnWarning'])
    run(['python3', 'site/check-links.py', out / 'site'])
    print('PASS: local docs, links and device-free examples; guest journey remains INCOMPLETE.', flush=True)


if __name__ == '__main__':
    try:
        main()
    except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
        print('docs-check: ' + str(exc), file=sys.stderr)
        sys.exit(1)
