#!/usr/bin/env python3
"""Bounded, device-free mutation adapter. All generated evidence is external."""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import time


def sha(data):
    return hashlib.sha256(data).hexdigest()


def git(repo, *args):
    return subprocess.check_output(['git', '-C', str(repo), *args])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--mutants', type=Path, default=Path(__file__).with_name('mutants.json'))
    args = parser.parse_args()
    repo = Path(__file__).resolve().parents[2]
    out = args.out.resolve()
    if out == repo or repo in out.parents:
        parser.error('--out must be outside the checkout')
    manifest_bytes = args.mutants.read_bytes()
    manifest = json.loads(manifest_bytes)
    families = manifest['families']
    assert 0 < len(families) <= 8
    assert len({f['id'] for f in families}) == len(families)
    assert len({f['test'] for f in families}) == len(families)
    head = git(repo, 'rev-parse', 'HEAD').decode().strip()
    # Archive committed content. Never edit, restore, hide, or remove checkout files.
    assert not git(repo, 'status', '--porcelain', '--untracked-files=all').strip(), 'commit candidate first'
    archive = git(repo, 'archive', 'HEAD')
    run = out / ('packet-' + str(time.time_ns()))
    run.mkdir(parents=True)
    (run / 'mutants.json').write_bytes(manifest_bytes)
    env = os.environ.copy()
    env.update(GOMAXPROCS='2', GOFLAGS='-p=2')
    for key, name in [('GOCACHE', 'go-build'), ('GOMODCACHE', 'go-mod'), ('GOPATH', 'go'), ('TMPDIR', 'tmp')]:
        path = out / 'cache' / name
        path.mkdir(parents=True, exist_ok=True)
        env[key] = str(path)
    packet = {'version': 1, 'head': head, 'base': manifest['base'],
              'manifest_sha256': sha(manifest_bytes), 'families': [],
              'policy': {'packets': 1, 'max_families': 8, 'workers': 2, 'device_access': False,
                         'stop_after_consecutive_no_gain': 2, 'provider_calls': 0},
              'checker_review': 'pending external checker; candidate mutants authored by Codex'}
    # Preserve the complete source archive, original oracles, corpus, and all logs.
    (run / 'source.tar').write_bytes(archive)
    for f in families:
        assert f['owner'] and f['bound']
        row = {k: f[k] for k in ('id', 'owner', 'test', 'fixture', 'source', 'bound', 'mutant')}
        original = git(repo, 'show', 'HEAD:' + f['source'])
        oracle = git(repo, 'show', 'HEAD:' + f['fixture'])
        row.update(source_sha256=sha(original), oracle_sha256=sha(oracle),
                   base_source_sha256=sha(git(repo, 'show', manifest['base'] + ':' + f['source'])),
                   corpus_sha256=sha(json.dumps(f, sort_keys=True).encode()))
        before, after = f['before'].encode(), f['after'].encode()
        assert original.count(before) == 1, f"{f['id']}: mutation anchor must match once"
        mutated = original.replace(before, after, 1)
        row['mutated_source_sha256'] = sha(mutated)
        for variant in ('original', 'mutant'):
            folder = run / f['id'] / variant
            folder.mkdir(parents=True)
            with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
                tar.extractall(folder, filter='data')
            if variant == 'mutant':
                (folder / f['source']).write_bytes(mutated)
            cmd = ['nice', '-n', '10', 'go', 'test', '-p', '2', '-count=1', '-timeout=30s',
                   '-json', '-run', '^' + f['test'] + '$', f['package']]
            log = folder.parent / (variant + '.jsonl')
            started = time.monotonic()
            with log.open('wb') as output:
                try:
                    result = subprocess.run(cmd, cwd=folder, env=env, stdout=output,
                                            stderr=subprocess.STDOUT, timeout=60)
                    status = result.returncode
                except subprocess.TimeoutExpired:
                    status = 124
            events = []
            for line in log.read_text().splitlines():
                try:
                    events.append(json.loads(line))
                except json.JSONDecodeError:
                    pass
            expected = 'pass' if variant == 'original' else 'fail'
            target = any(e.get('Test') == f['test'] and e.get('Action') == expected for e in events)
            diagnostic = any(e.get('Test') == f['test'] and 'oracle:' in e.get('Output', '') for e in events)
            ok = (status == 0 and target) if variant == 'original' else (status == 1 and target and diagnostic)
            row[variant] = {'command': cmd, 'exit_code': status, 'ok': ok,
                            'seconds': round(time.monotonic() - started, 3),
                            'log': str(log.relative_to(run)), 'log_sha256': sha(log.read_bytes())}
            print(f"{f['id']} {variant}: exit={status} {'PASS' if ok else 'FAIL'}", flush=True)
        row['killed'] = row['original']['ok'] and row['mutant']['ok']
        packet['families'].append(row)
        (run / 'packet.json').write_text(json.dumps(packet, indent=2) + '\n')
    packet['killed_mutants'] = sum(f['killed'] for f in packet['families'])
    packet['zero_gain_packets'] = int(packet['killed_mutants'] == 0)
    (run / 'packet.json').write_text(json.dumps(packet, indent=2) + '\n')
    print(f"packet={run / 'packet.json'} killed={packet['killed_mutants']}/{len(families)}")
    return 0 if all(f['killed'] for f in packet['families']) else 1


if __name__ == '__main__':
    raise SystemExit(main())
