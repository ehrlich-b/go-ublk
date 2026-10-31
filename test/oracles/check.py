#!/usr/bin/env python3
"""Bounded device-free mutation adapter; preserves all evidence externally."""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tarfile
import time

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PARENT = '9aa7c389c0357716148886c1631030e256a8021d'
RELEASE_BASE = '905f3d4976163df413079806f141b2a3edf21e16'
RELEASE_INPUT = 'internal/queue/adapter.go'


class Rejected(ValueError):
    pass


def require(condition, reason):
    if not condition:
        raise Rejected(reason)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def git(repo, *args):
    return subprocess.check_output(['git', '-C', str(repo), *args])


def json_bytes(value):
    return (json.dumps(value, indent=2) + '\n').encode()


def command(family):
    return ['nice', '-n', '10', 'go', 'test', '-p', '2', '-count=1',
            '-timeout=30s', '-json', '-run', '^' + family['test'] + '$', family['package']]


def input_digest(contracts, path):
    if path == RELEASE_INPUT and 'release_input' in contracts:
        return contracts['release_input']['sha256']
    migrated = contracts.get('module_path_migration', {}).get('files', {})
    return migrated.get(path, contracts['frozen_files'][path])


def validate_frozen_files(contracts, blobs, retained, release_base=None):
    migration = contracts.get('module_path_migration')
    migrated = {}
    if migration is not None:
        require(migration['from'] == 'github.com/ehrlich-b/go-ublk' and
                migration['to'] == 'ublk.ehrlich.dev/go-ublk', 'changed module migration')
        migrated = migration['files']
        require(set(migrated) <= set(contracts['frozen_files']), 'unknown migrated input')
    release = contracts.get('release_input')
    if release is not None:
        require(release_base is not None and release['commit'] == RELEASE_BASE and
                release['path'] == RELEASE_INPUT, 'changed release input provenance')
        expected = release_base.replace(migration['from'].encode(), migration['to'].encode())
        require(sha(expected) == release['sha256'], 'changed release input registry')
    for path, digest in contracts['frozen_files'].items():
        original = retained[path]
        require(sha(original) == digest, 'changed frozen registry')
        if path in migrated:
            require(path.endswith('.go'), 'migration requires Go input')
            expected = original.replace(migration['from'].encode(), migration['to'].encode())
            require(expected != original and sha(expected) == migrated[path],
                    'changed migration registry')
        if path != 'test/oracles/check.py':
            require(sha(blobs[path]) == input_digest(contracts, path), 'changed frozen input ' + path)


def validate_manifest(manifest, contracts, blobs):
    families = manifest.get('families', [])
    expected = {f['id']: f for f in contracts['families']}
    ids = [f['id'] for f in families]
    require(len(ids) == len(set(ids)), 'duplicate family')
    require(set(ids) == set(expected), 'missing or unexpected family')
    require(len({f['test'] for f in families}) == len(families), 'duplicate test')
    require(manifest['base'] == contracts['base'], 'stale base')
    independent = manifest.get('version') == 2
    if independent:
        require(manifest.get('source_commit') == contracts['source_commit'], 'stale source commit')
        require(manifest.get('provenance', {}).get('role') == 'independent checker supplier',
                'missing independent provenance')
    else:
        require(manifest.get('version') == 1, 'unsupported manifest')
    for f in families:
        c = expected[f['id']]
        for key in ('owner', 'test', 'fixture', 'package', 'bound'):
            require(f[key] == c[key], 'changed contract ' + key)
        source = c['independent_source'] if independent else c['source']
        require(f['source'] == source, 'changed contract source')
        require(sha(blobs[source]) == input_digest(contracts, source), 'stale source hash')
        require(sha(blobs[f['fixture']]) == input_digest(contracts, f['fixture']), 'stale oracle hash')
        if independent:
            require(f.get('source_sha256') == sha(blobs[source]), 'stale source hash')
            require(f.get('oracle_sha256') == sha(blobs[f['fixture']]), 'stale oracle hash')
            require(f.get('assertion') in c['assertions'], 'unknown oracle assertion')
            require(bool(f.get('rationale')), 'missing semantic rationale')
            require(isinstance(f.get('benign'), dict), 'missing benign control')
        for patch in ([f, f['benign']] if independent else [f]):
            require(bool(patch['before']) and patch['before'] != patch['after'], 'empty mutation')
            require(blobs[source].count(patch['before'].encode()) == 1, 'mutation anchor must match once')
    return independent


def classify(raw, status, timed_out, family, variant, assertion):
    """Accept only a complete go test JSON stream for exactly the named test."""
    if timed_out or status == 124 or b'panic: test timed out' in raw:
        return False, 'timeout'
    events = []
    for line in raw.decode(errors='replace').splitlines():
        # Go emits module-download notices outside its JSON test stream. Keep
        # them in the log; they carry no test outcome and cannot establish a kill.
        if re.fullmatch(r'go: downloading \S+ v\S+', line):
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            return False, 'compile or non-JSON failure'
        if not isinstance(event, dict):
            return False, 'malformed event'
        events.append(event)
    output = ''.join(e.get('Output', '') for e in events)
    if any(e.get('Action') == 'build-fail' for e in events) or '[build failed]' in output:
        return False, 'compile failure'
    if 'panic:' in output or 'fatal error:' in output or 'WARNING: DATA RACE' in output:
        return False, 'unrelated failure'
    test = family['test']
    if any(e.get('Test') not in (None, test) for e in events):
        return False, 'unrelated test'
    package = family['package'].removeprefix('./')
    if any(not (e.get('Package', '') == package or e.get('Package', '').endswith('/' + package))
           for e in events):
        return False, 'unrelated package'
    actions = [e.get('Action') for e in events if e.get('Test') == test]
    if actions.count('run') != 1:
        return False, 'missing test'
    if 'skip' in actions:
        return False, 'skipped test'
    terminal = [a for a in actions if a in ('pass', 'fail')]
    package_terminal = [e.get('Action') for e in events if not e.get('Test') and
                        e.get('Action') in ('pass', 'fail')]
    diagnostics = [e.get('Output', '') for e in events if e.get('Test') == test and
                   re.match(r'^\s+\S+\.go:\d+: ', e.get('Output', ''))]
    if variant != 'mutant':
        ok = status == 0 and terminal == ['pass'] and package_terminal == ['pass'] and not diagnostics
        return ok, 'pass' if ok else 'original or benign failure'
    # Bind the failure to the frozen consuming fixture and exact named assertion.
    pattern = r'^\s+' + re.escape(Path(family['fixture']).name) + r':\d+: ' + re.escape(assertion)
    intended = len(diagnostics) == 1 and re.match(pattern, diagnostics[0]) is not None
    ok = status == 1 and terminal == ['fail'] and package_terminal == ['fail'] and intended
    return ok, 'intended assertion' if ok else 'unrelated failure'


def execute(cmd, cwd, env, log, timeout=60):
    started = time.monotonic()
    timed_out = False
    with log.open('wb') as output:
        proc = subprocess.Popen(cmd, cwd=cwd, env=env, stdout=output,
                                stderr=subprocess.STDOUT, start_new_session=True)
        try:
            status = proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()
            status = 124
    return {'command': cmd, 'cwd': str(cwd), 'exit_code': status, 'timed_out': timed_out,
            'seconds': round(time.monotonic() - started, 3), 'log_sha256': sha(log.read_bytes())}


def archive_blobs(archive):
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        return {m.name: tar.extractfile(m).read() for m in tar.getmembers() if m.isfile()}


def context(repo, manifest_path):
    require(not git(repo, 'status', '--porcelain', '--untracked-files=all').strip(), 'commit candidate first')
    head = git(repo, 'rev-parse', 'HEAD').decode().strip()
    manifest_path = manifest_path.resolve()
    require(repo in manifest_path.parents, 'manifest must be committed inside checkout')
    relative = str(manifest_path.relative_to(repo))
    archive = git(repo, 'archive', head)
    blobs = archive_blobs(archive)
    require(relative in blobs and blobs[relative] == manifest_path.read_bytes(), 'uncommitted manifest')
    contracts = json.loads(blobs['test/oracles/frozen-contracts.json'])
    # Check the registry itself against the retained commit, not just its own claims.
    require(contracts['source_commit'] == PARENT, 'changed frozen source commit')
    retained = json.loads(git(repo, 'show', PARENT + ':test/oracles/mutants.json'))
    require(contracts['base'] == retained['base'], 'changed frozen base')
    frozen_families = {f['id']: f for f in retained['families']}
    require(len(contracts['families']) == 8 and
            {c['id'] for c in contracts['families']} == set(frozen_families), 'missing frozen family')
    for c in contracts['families']:
        for key in ('owner', 'test', 'fixture', 'package', 'source', 'bound'):
            require(c[key] == frozen_families[c['id']][key], 'changed frozen consumer')
        oracle = git(repo, 'show', PARENT + ':' + c['fixture']).decode()
        require(all(a in oracle for a in c['assertions']), 'unfrozen assertion')
    retained_blobs = {path: git(repo, 'show', contracts['source_commit'] + ':' + path)
                      for path in contracts['frozen_files']}
    release_base = git(repo, 'show', RELEASE_BASE + ':' + RELEASE_INPUT)
    validate_frozen_files(contracts, blobs, retained_blobs, release_base)
    manifest = json.loads(blobs[relative])
    independent = validate_manifest(manifest, contracts, blobs)
    binding = {'head': head, 'source_commit': contracts['source_commit'], 'base': contracts['base'],
               'manifest': relative, 'manifest_sha256': sha(blobs[relative]),
               'archive_sha256': sha(archive),
               'checker_sha256': sha(blobs['test/oracles/check.py']),
               'contracts_sha256': sha(blobs['test/oracles/frozen-contracts.json']),
               'selftest_sha256': sha(blobs['test/oracles/check_selftest.py'])}
    return archive, blobs, contracts, manifest, independent, binding


def validate_packet(packet, run, blobs, contracts, manifest, independent, binding):
    for key, value in binding.items():
        require(packet.get(key) == value, 'stale packet ' + key)
    require(sha((run / 'source.tar').read_bytes()) == binding['archive_sha256'], 'stale source archive')
    require(sha((run / 'manifest.json').read_bytes()) == binding['manifest_sha256'], 'stale manifest copy')
    expected = {f['id']: f for f in manifest['families']}
    rows = packet.get('families', [])
    ids = [r['id'] for r in rows]
    require(len(ids) == len(set(ids)), 'duplicate packet family')
    require(set(ids) == set(expected), 'missing packet family')
    c_by_id = {c['id']: c for c in contracts['families']}
    for row in rows:
        f = expected[row['id']]
        require(row['test'] == f['test'] and row['owner'] == f['owner'], 'changed packet consumer')
        require(row['source_sha256'] == sha(blobs[f['source']]), 'stale source hash')
        require(row['oracle_sha256'] == sha(blobs[f['fixture']]), 'stale oracle hash')
        assertion = f['assertion'] if independent else c_by_id[f['id']]['original_assertion']
        variants = ['original', 'benign', 'mutant'] if independent else ['original', 'mutant']
        require(set(row['runs']) == set(variants), 'missing variant')
        for variant in variants:
            result = row['runs'][variant]
            folder = run / f['id'] / variant
            original = blobs[f['source']]
            patch = f['benign'] if variant == 'benign' else f
            mutated = original if variant == 'original' else original.replace(
                patch['before'].encode(), patch['after'].encode(), 1)
            require(result['source_sha256'] == sha(mutated), 'stale variant source hash')
            # Verify all archived input files, so no extra changes can explain the kill.
            require({str(p.relative_to(folder)) for p in folder.rglob('*') if p.is_file()} == set(blobs),
                    'unexpected variant input')
            for path, data in blobs.items():
                require((folder / path).read_bytes() == (mutated if path == f['source'] else data),
                        'changed variant input ' + path)
            require(result['command'] == command(f) and result['cwd'] == str(folder), 'changed execution argv/cwd')
            logfile = run / (f['id'] + '/' + variant + '.jsonl')
            require(result['log'] == str(logfile.relative_to(run)), 'changed log path')
            raw = logfile.read_bytes()
            require(result['log_sha256'] == sha(raw), 'stale log hash')
            ok, reason = classify(raw, result['exit_code'], result['timed_out'], f, variant, assertion)
            require(ok, f['id'] + '/' + variant + ': ' + reason)
            require(result['ok'] is True and result['reason'] == reason, 'changed classification')
        require(row['killed'] is True, 'missed kill')
    require(packet.get('killed_mutants') == len(expected), 'incorrect kill count')
    return True


def run_packet(repo, out, manifest_path):
    archive, blobs, contracts, manifest, independent, binding = context(repo, manifest_path)
    run = out / ('packet-' + str(time.time_ns()))
    run.mkdir(parents=True)
    (run / 'source.tar').write_bytes(archive)
    (run / 'manifest.json').write_bytes(manifest_path.read_bytes())
    env = os.environ.copy()
    env.update(GOMAXPROCS='2', GOFLAGS='-p=2', PYTHONDONTWRITEBYTECODE='1')
    for key, name in [('GOCACHE', 'go-build'), ('GOMODCACHE', 'go-mod'), ('GOPATH', 'go'), ('TMPDIR', 'tmp')]:
        path = out.parent / 'cache' / name
        path.mkdir(parents=True, exist_ok=True)
        env[key] = str(path)
    packet = dict(binding, version=2, families=[], independent=independent,
                  environment={key: env[key] for key in ('GOMAXPROCS', 'GOFLAGS', 'GOCACHE', 'GOMODCACHE', 'GOPATH', 'TMPDIR')},
                  provenance=manifest.get('provenance', {'role': 'historical generator supplied mutants'}),
                  qualification={'device_access': False, 'provider_calls': 0, 'workers': 2, 'generation': False})
    c_by_id = {c['id']: c for c in contracts['families']}
    for f in manifest['families']:
        original = blobs[f['source']]
        row = {'id': f['id'], 'test': f['test'], 'owner': f['owner'], 'source_sha256': sha(original),
               'oracle_sha256': sha(blobs[f['fixture']]), 'runs': {}}
        assertion = f['assertion'] if independent else c_by_id[f['id']]['original_assertion']
        for variant in (['original', 'benign', 'mutant'] if independent else ['original', 'mutant']):
            folder = run / f['id'] / variant
            folder.mkdir(parents=True)
            with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
                tar.extractall(folder, filter='data')
            patch = f['benign'] if variant == 'benign' else f
            data = original if variant == 'original' else original.replace(patch['before'].encode(), patch['after'].encode(), 1)
            if variant != 'original':
                (folder / f['source']).write_bytes(data)
            log = folder.parent / (variant + '.jsonl')
            result = execute(command(f), folder, env, log)
            ok, reason = classify(log.read_bytes(), result['exit_code'], result['timed_out'], f, variant, assertion)
            result.update(log=str(log.relative_to(run)), source_sha256=sha(data), ok=ok, reason=reason)
            row['runs'][variant] = result
            print(f"{f['id']} {variant}: exit={result['exit_code']} {ok} ({reason})", flush=True)
        row['killed'] = all(r['ok'] for r in row['runs'].values())
        packet['families'].append(row)
        (run / 'packet.json').write_bytes(json_bytes(packet))
    packet['killed_mutants'] = sum(r['killed'] for r in packet['families'])
    (run / 'packet.json').write_bytes(json_bytes(packet))
    # Retain failures and partial output; never rewrite the oracle to obtain a kill.
    validate_packet(packet, run, blobs, contracts, manifest, independent, binding)
    print('packet=' + str(run / 'packet.json'), flush=True)
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path)
    parser.add_argument('--mutants', type=Path, default=HERE / 'mutants.json')
    parser.add_argument('--selftest', action='store_true')
    parser.add_argument('--verify', type=Path)
    args = parser.parse_args()
    try:
        if args.verify:
            archive, blobs, contracts, manifest, independent, binding = context(ROOT, args.mutants)
            packet = json.loads(args.verify.read_bytes())
            validate_packet(packet, args.verify.resolve().parent, blobs, contracts, manifest, independent, binding)
            print('PASS: packet hashes, all source inputs, commands and classifications verified')
            return 0
        require(args.out is not None, '--out required')
        out = args.out.resolve()
        require(out != ROOT and ROOT not in out.parents, '--out must be outside checkout')
        out.mkdir(parents=True, exist_ok=True)
        if args.selftest:
            sys.dont_write_bytecode = True
            sys.modules['check'] = sys.modules[__name__]
            from check_selftest import selftest
            return selftest(out)
        return run_packet(ROOT, out, args.mutants.resolve())
    except (Rejected, KeyError, TypeError, ValueError, OSError) as exc:
        print('REJECTED: ' + str(exc), file=sys.stderr)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
