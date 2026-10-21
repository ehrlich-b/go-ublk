#!/usr/bin/env python3
"""Replay trusted, frozen recovery commands without assigning product approval."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import shutil
import subprocess
import sys
import time
import uuid


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def write(path, value):
    path.write_text(json.dumps(value, indent=2) + '\n')


def git(path, *args):
    return subprocess.check_output(['git', '-C', str(path), *args], text=True).strip()


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def validate(manifest):
    require(manifest['version'] == 1 and manifest['kind'] == 'recovery', 'unsupported contract')
    require(manifest['inputs'] and manifest['snapshots'] and manifest['jobs'], 'empty inventory')
    ids = [job['id'] for job in manifest['jobs']]
    require(len(ids) == len(set(ids)), 'duplicate job')
    for item in manifest['inputs']:
        require(sha(item['path']) == item['sha256'], 'input hash mismatch: ' + item['path'])
    for item in manifest['snapshots']:
        require(re.fullmatch('[0-9a-f]{40}', item['head']), 'full commit required')
        require(git(item['path'], 'rev-parse', 'HEAD') == item['head'], 'candidate head mismatch')
        require(git(item['path'], 'rev-parse', 'HEAD^{tree}') == item['tree'], 'candidate tree mismatch')
        require(git(item['path'], 'branch', '--show-current') == item['branch'], 'candidate branch mismatch')
        require(not git(item['path'], 'status', '--porcelain', '--untracked-files=all'), 'candidate dirty')
    for job in manifest['jobs']:
        require(re.fullmatch('[A-Za-z0-9_-]+', job['id']), 'invalid job id')
        require(isinstance(job['argv'], list) and job['argv'] and
                all(isinstance(a, str) for a in job['argv']), 'argv required')
        require(0 < job['timeout'] <= 900, 'invalid deadline')
        require(isinstance(job['expected_exit'], int) and job['expected_exit'] >= 0, 'invalid exit')
        require(job['expected_exit'] == 0 or job.get('diagnostic'), 'failure diagnostic required')


def verify_rows(manifest, packet, directory):
    require(packet['manifest_sha256'] == manifest['_hash'], 'stale manifest')
    require(packet['adapter_sha256'] == sha(__file__), 'stale adapter')
    require(len(packet['results']) == len(manifest['jobs']), 'missing job')
    for job, row in zip(manifest['jobs'], packet['results']):
        require(row['id'] == job['id'], 'job inventory mismatch')
        require(row['argv'] == job['argv'] and row['env'] == job['env'], 'execution contract mismatch')
        require(not row['timed_out'], 'timeout')
        require(row['exit_code'] == job['expected_exit'], 'unexpected exit: ' + job['id'])
        log = directory / (job['id'] + '.log')
        require(row['log_sha256'] == sha(log), 'log hash mismatch')
        artifacts = row['artifacts']
        require([a['source'] for a in artifacts] == job.get('outputs', []), 'output inventory mismatch')
        for index, artifact in enumerate(artifacts):
            stored = directory / (job['id'] + '-artifacts') / str(index)
            require(sha(stored) == artifact['sha256'], 'output hash mismatch')
        if job.get('diagnostic'):
            require(job['diagnostic'] in log.read_text(errors='replace'), 'missing diagnostic: ' + job['id'])
        require(row['classification'] == ('completed' if job['expected_exit'] == 0 else
                                         'reproduced_failure'), 'incorrect classification')


def execute(manifest, out):
    validate(manifest)
    destination = out.resolve()
    source = Path(__file__).resolve().parents[2]
    roots = [source] + [Path(item['path']).resolve() for item in manifest['snapshots']]
    require(all(destination != root and root not in destination.parents for root in roots),
            'output must be outside source checkouts')
    # New directories preserve every execution, including timeouts and failed attempts.
    out.mkdir(parents=True, exist_ok=True)
    directory = out / ('execution-' + uuid.uuid4().hex)
    directory.mkdir()
    packet = {'version': 1, 'scope': 'recovery evidence only',
              'manifest_sha256': manifest['_hash'], 'adapter_sha256': sha(__file__), 'results': []}
    for job in manifest['jobs']:
        log = directory / (job['id'] + '.log')
        start = time.monotonic()
        timed_out = False
        with log.open('wb') as stream:
            proc = subprocess.Popen(job['argv'], cwd=job['cwd'], env=job['env'],
                                    stdout=stream, stderr=subprocess.STDOUT, start_new_session=True)
            try:
                proc.wait(timeout=job['timeout'])
            except subprocess.TimeoutExpired:
                timed_out = True
                os.killpg(proc.pid, signal.SIGKILL)
                proc.wait()
        artifacts = []
        for index, source in enumerate(job.get('outputs', [])):
            target = directory / (job['id'] + '-artifacts') / str(index)
            target.parent.mkdir(exist_ok=True)
            shutil.copyfile(source, target)
            artifacts.append({'source': source, 'sha256': sha(target)})
        packet['results'].append({'id': job['id'], 'argv': job['argv'], 'env': job['env'],
                                  'exit_code': proc.returncode, 'timed_out': timed_out,
                                  'seconds': time.monotonic() - start, 'log_sha256': sha(log),
                                  'artifacts': artifacts,
                                  'classification': 'completed' if proc.returncode == 0 else
                                  'reproduced_failure' if proc.returncode == job['expected_exit'] and
                                  not timed_out else 'failed'})
        write(directory / 'packet.json', packet)
        print(job['id'], proc.returncode, flush=True)
    validate(manifest)
    verify_rows(manifest, packet, directory)
    print(directory / 'packet.json')
    return directory


def load(path):
    manifest = json.loads(path.read_text())
    manifest['_hash'] = sha(path)
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['run', 'check', 'selftest'])
    parser.add_argument('--kind', required=True, choices=['recovery'])
    parser.add_argument('--manifest', type=Path)
    parser.add_argument('--out', type=Path)
    parser.add_argument('--packet', type=Path)
    args = parser.parse_args()
    if args.action == 'selftest':
        subprocess.run([sys.executable, '-B', str(Path(__file__).with_name('test_recovery.py'))], check=True)
        return
    require(args.manifest is not None, 'manifest required')
    manifest = load(args.manifest)
    if args.action == 'run':
        require(args.out is not None, 'output required')
        execute(manifest, args.out)
    else:
        require(args.packet is not None, 'packet directory required')
        validate(manifest)
        packets = sorted(args.packet.glob('execution-*/packet.json'))
        require(bool(packets), 'missing execution packet')
        for path in packets:
            verify_rows(manifest, json.loads(path.read_text()), path.parent)
        # Reexecute the frozen inventory; a saved status is never sufficient.
        execute(manifest, args.packet / 'verification')
        print('raw evidence checked and command inventory reexecuted; scope remains recovery only')


if __name__ == '__main__':
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
