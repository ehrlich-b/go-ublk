#!/usr/bin/env python3
"""Bind Make-built offline binaries to the source snapshot before their build."""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location('batch_copy_plan', ROOT / 'scripts/batch-copy-plan.py')
planner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(planner)


def local(path):
    path = Path(path).resolve()
    path.relative_to(ROOT / '.scratch')
    return path


def check_environment():
    required = {'GOPROXY': 'off', 'GOSUMDB': 'off', 'GOTOOLCHAIN': 'local',
                'GOFLAGS': '-p=2', 'GOMAXPROCS': '2'}
    for key, expected in required.items():
        if os.environ.get(key) != expected:
            raise ValueError(f'{key} must be {expected}; source scripts/batch-copy-env.sh from Bash')
    for key in ('TMPDIR', 'GOTMPDIR', 'GOCACHE', 'GOMODCACHE', 'GOPATH'):
        if not os.environ.get(key):
            raise ValueError(f'{key} must be clone-local')
        local(os.environ[key])


def seal(snapshot, actual, compiler):
    for key in ('head', 'tree_sha256', 'sources', 'dirty'):
        if snapshot[key] != actual[key]:
            raise ValueError(f'source changed during binary build: {key}')
    binaries = {name: item['sha256'] for name, item in actual['binaries'].items()}
    if any(not value for value in binaries.values()) or not compiler.startswith('go version '):
        raise ValueError('missing built binary or compiler receipt')
    return {'schema': 1, 'head': actual['head'], 'tree_sha256': actual['tree_sha256'],
            'sources': actual['sources'], 'dirty': actual['dirty'], 'binaries': binaries,
            'compiler': compiler.strip(), 'target': 'linux/amd64', 'cgo': False,
            'method': 'Make snapshot before dispatch-vm-binaries and verify build; exact snapshot checked after build',
            'offline': True}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    phase = parser.add_mutually_exclusive_group(required=True)
    phase.add_argument('--snapshot')
    phase.add_argument('--seal')
    parser.add_argument('--binary-dir', default='.scratch/vm-bin')
    args = parser.parse_args()
    check_environment()
    binary_dir = local(args.binary_dir)
    binary_dir.mkdir(parents=True, exist_ok=True)
    current = planner.provenance(str(binary_dir.relative_to(ROOT)))
    if args.snapshot:
        path = local(args.snapshot)
        path.write_text(json.dumps(current, indent=2, sort_keys=True) + '\n')
        print(f'Snapshotted {len(current["sources"])} files; dirty={current["dirty"]}')
    else:
        snapshot = json.loads(local(args.seal).read_text())
        result = seal(snapshot, current, (binary_dir / 'batch-copy-toolchain.txt').read_text())
        (binary_dir / 'batch-copy-build.json').write_text(json.dumps(result, indent=2, sort_keys=True) + '\n')
        print(f'Bound {len(result["binaries"])} Linux binaries to {result["head"]}; dirty={result["dirty"]}')


if __name__ == '__main__':
    try:
        main()
    except (ValueError, OSError, KeyError) as exc:
        print(f'batch-copy-build: {exc}', file=sys.stderr)
        sys.exit(2)
