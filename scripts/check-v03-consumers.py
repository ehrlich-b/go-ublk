#!/usr/bin/env python3
"""Compile/run no-device public consumers in isolated external Go modules.

Historical source must be a scratch export of committed objects. No dependency
fetch, installation, device creation or built CLI execution occurs here.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def probe(source, fixture, label, output):
    work = Path(tempfile.mkdtemp(prefix=label + '-', dir=output))
    shutil.copytree(ROOT / 'testdata/v03-consumers' / fixture, work, dirs_exist_ok=True)
    (work / 'go.mod').write_text(
        'module example.invalid/v03-' + fixture + '\n\ngo 1.25\n\n'
        'require github.com/ehrlich-b/go-ublk v0.0.0\n'
        'replace github.com/ehrlich-b/go-ublk => ' + str(source) + '\n')
    shutil.copyfile(source / 'go.sum', work / 'go.sum')
    command = ['go', 'test', '-mod=mod', '-json', '-count=1', '-timeout=30s', './...']
    run = subprocess.run(command, cwd=work, capture_output=True, text=True, timeout=90)
    (work / 'test.jsonl').write_text(run.stdout)
    (work / 'stderr.txt').write_text(run.stderr)
    events = [json.loads(line) for line in run.stdout.splitlines() if line.startswith('{')]
    passed = [e['Test'] for e in events if e.get('Action') == 'pass' and e.get('Test')]
    failed = [e for e in events if e.get('Action') in ('fail', 'build-fail', 'skip')]
    assert run.returncode == 0 and passed and not failed, (label, fixture, run.stderr, run.stdout)
    library = [source / 'go.mod', source / 'go.sum'] + [p for p in source.glob('*.go') if not p.name.endswith('_test.go')] + [p for p in (source / 'internal').rglob('*.go') if not p.name.endswith('_test.go')]
    hashes = {str(p.relative_to(source)): hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(library)}
    return {'source': str(source), 'compiled_library_sha256': hashes, 'fixture': fixture, 'label': label,
            'status': 'PASS', 'tests': passed, 'command': command, 'directory': str(work)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--source', type=Path, default=ROOT)
    parser.add_argument('--label', default='candidate')
    parser.add_argument('--output', type=Path, default=ROOT / '.scratch/consumers')
    parser.add_argument('--legacy-only', action='store_true')
    args = parser.parse_args()
    source, output = args.source.resolve(), args.output.resolve()
    assert output.is_relative_to(ROOT / '.scratch'), 'consumer output must be private scratch'
    assert source == ROOT or source.is_relative_to(ROOT / '.scratch'), 'source must be candidate or scratch export'
    assert os.environ.get('GOPROXY') == 'off' and os.environ.get('GOTOOLCHAIN') == 'local'
    output.mkdir(parents=True, exist_ok=True)
    assert not (output / (args.label + '.json')).exists(), 'preserve previous consumer receipts'
    rows = [probe(source, fixture, args.label, output)
            for fixture in (['legacy'] if args.legacy_only else ['legacy', 'checked'])]
    report = {'qualification': 'public compilation and in-process no-device assertions only',
              'go': subprocess.check_output(['go', 'version'], text=True).strip(), 'rows': rows}
    (output / (args.label + '.json')).write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report, indent=2))


if __name__ == '__main__':
    main()
