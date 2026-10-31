"""Independent synthetic fixtures for the adapter's rejection boundaries."""
import copy
import io
import json
import os
from pathlib import Path
import tarfile
import time

from check import (RELEASE_BASE, RELEASE_INPUT, Rejected, classify, command, execute, json_bytes, require, sha,
                   validate_frozen_files, validate_manifest, validate_packet)


IDS = ['snapshot-isolation', 'snapshot-offset', 'snapshot-bounds', 'backend-short',
       'completion-counts', 'cancellation', 'request-ownership', 'stale-completion']
SOURCE = b'package control\nconst mode = 0\n'
ORACLE = b'''package control
import ("testing"; "time")
func TestOracleFixture(t *testing.T) {
 switch mode {
 case 1: t.Fatal("oracle: fixture state")
 case 2: t.Fatal("unrelated storage failure")
 case 3: time.Sleep(90 * time.Second)
 }
}
'''


def fixture_manifest():
    """Build contracts from synthetic inputs, never from the production mutant set."""
    blobs = {'go.mod': b'module oraclefixtures\n\ngo 1.24\n',
             'control/control.go': SOURCE, 'control/control_test.go': ORACLE}
    contracts = {'base': 'synthetic-base', 'source_commit': 'synthetic-source',
                 'frozen_files': {p: sha(b) for p, b in blobs.items()}, 'families': []}
    manifest = {'version': 2, 'base': 'synthetic-base', 'source_commit': 'synthetic-source',
                'provenance': {'role': 'independent checker supplier'}, 'families': []}
    for i, ident in enumerate(IDS):
        f = {'id': ident, 'owner': 'synthetic consumer ' + ident,
             'test': 'TestOracleFixture' + (str(i) if i else ''),
             'package': './control', 'fixture': 'control/control_test.go',
             'source': 'control/control.go', 'bound': 'one constant, one observation',
             'before': 'const mode = 0', 'after': 'const mode = 1',
             'assertion': 'oracle: fixture state', 'mutant': 'synthetic-state',
             'rationale': 'Synthetic fixture with a named state assertion.',
             'source_sha256': sha(SOURCE), 'oracle_sha256': sha(ORACLE),
             'benign': {'before': 'const mode = 0', 'after': 'const mode = +0'}}
        c = {k: f[k] for k in ('id', 'owner', 'test', 'package', 'fixture', 'source', 'bound')}
        c.update(independent_source=f['source'], assertions=[f['assertion']],
                 original_assertion=f['assertion'])
        contracts['families'].append(c)
        manifest['families'].append(f)
    return blobs, contracts, manifest


def make_packet(root, blobs, contracts, manifest, env, mutant_after=None, limit=60):
    # Packets use a single independently constructed fixture family. Production
    # entry points additionally pin the complete eight-family committed registry.
    contracts = copy.deepcopy(contracts)
    manifest = copy.deepcopy(manifest)
    contracts['families'] = contracts['families'][:1]
    manifest['families'] = manifest['families'][:1]
    f = manifest['families'][0]
    if mutant_after:
        f['after'] = mutant_after
    validate_manifest(manifest, contracts, blobs)
    root.mkdir(parents=True)
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode='w') as tar:
        for name, data in blobs.items():
            entry = tarfile.TarInfo(name)
            entry.size = len(data)
            tar.addfile(entry, io.BytesIO(data))
    archive = buffer.getvalue()
    (root / 'source.tar').write_bytes(archive)
    (root / 'manifest.json').write_bytes(json_bytes(manifest))
    binding = {'head': 'synthetic-head', 'source_commit': 'synthetic-source',
               'base': 'synthetic-base', 'manifest': 'synthetic.json',
               'manifest_sha256': sha(json_bytes(manifest)), 'archive_sha256': sha(archive),
               'checker_sha256': sha(b'independent fixture checker'),
               'contracts_sha256': sha(json_bytes(contracts)), 'selftest_sha256': sha(b'fixture tests')}
    row = {'id': f['id'], 'test': f['test'], 'owner': f['owner'],
           'source_sha256': sha(SOURCE), 'oracle_sha256': sha(ORACLE), 'runs': {}}
    for variant in ['original', 'benign', 'mutant']:
        folder = root / f['id'] / variant
        folder.mkdir(parents=True)
        patch = f['benign'] if variant == 'benign' else f
        mutated = SOURCE if variant == 'original' else SOURCE.replace(
            patch['before'].encode(), patch['after'].encode())
        for path, data in blobs.items():
            dest = folder / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(mutated if path == f['source'] else data)
        log = folder.parent / (variant + '.jsonl')
        result = execute(command(f), folder, env, log, timeout=limit if variant == 'mutant' else 60)
        ok, reason = classify(log.read_bytes(), result['exit_code'], result['timed_out'], f, variant, f['assertion'])
        result.update(source_sha256=sha(mutated), log=str(log.relative_to(root)), ok=ok, reason=reason)
        row['runs'][variant] = result
    row['killed'] = all(r['ok'] for r in row['runs'].values())
    packet = dict(binding, families=[row], killed_mutants=int(row['killed']))
    (root / 'packet.json').write_bytes(json_bytes(packet))
    return packet, root, blobs, contracts, manifest, True, binding


def selftest(out):
    run = out / ('selftest-' + str(time.time_ns()))
    run.mkdir(parents=True)
    blobs, contracts, manifest = fixture_manifest()
    env = os.environ.copy()
    env.update(GOMAXPROCS='2', GOFLAGS='-p=2')
    for key, name in [('GOCACHE', 'go-build'), ('GOMODCACHE', 'go-mod'), ('GOPATH', 'go'), ('TMPDIR', 'tmp')]:
        path = out.parent / 'cache' / name
        path.mkdir(parents=True, exist_ok=True)
        env[key] = str(path)
    results = []

    def accept(name, callback):
        callback()
        results.append({'control': name, 'accepted': True})
        print('PASS valid control: ' + name, flush=True)

    def reject(name, reason, callback):
        try:
            callback()
        except Rejected as exc:
            require(reason in str(exc), name + ': wrong rejection ' + str(exc))
            results.append({'control': name, 'rejected': str(exc), 'expected': reason})
            print('PASS rejected control: ' + name + ': ' + str(exc), flush=True)
        else:
            raise Rejected(name + ': invalid control accepted')

    accept('eight-family synthetic manifest', lambda: validate_manifest(manifest, contracts, blobs))
    historical = dict(blobs)
    historical['control/control.go'] = b'package control\n// github.com/ehrlich-b/go-ublk\nconst mode = 0\n'
    migrated = dict(historical)
    migrated['control/control.go'] = historical['control/control.go'].replace(
        b'github.com/ehrlich-b/go-ublk', b'ublk.ehrlich.dev/go-ublk')
    migrated_contracts = copy.deepcopy(contracts)
    migrated_contracts['frozen_files'] = {p: sha(b) for p, b in historical.items()}
    migrated_contracts['module_path_migration'] = {
        'from': 'github.com/ehrlich-b/go-ublk', 'to': 'ublk.ehrlich.dev/go-ublk',
        'files': {'control/control.go': sha(migrated['control/control.go'])}}
    accept('historical frozen inputs', lambda: validate_frozen_files(
        dict(contracts, frozen_files={p: sha(b) for p, b in historical.items()}), historical, historical))
    accept('module migration preserves historical hashes', lambda: validate_frozen_files(
        migrated_contracts, migrated, historical))
    release_original = historical['control/control.go']
    release_base = release_original.replace(b'mode = 0', b'mode = 2')
    release_current = release_base.replace(b'github.com/ehrlich-b/go-ublk', b'ublk.ehrlich.dev/go-ublk')
    release_historical = {RELEASE_INPUT: release_original}
    release_blobs = {RELEASE_INPUT: release_current}
    release_contracts = {'frozen_files': {RELEASE_INPUT: sha(release_original)},
        'module_path_migration': {'from': 'github.com/ehrlich-b/go-ublk',
            'to': 'ublk.ehrlich.dev/go-ublk',
            'files': {RELEASE_INPUT: sha(migrated['control/control.go'])}},
        'release_input': {'commit': RELEASE_BASE, 'path': RELEASE_INPUT,
                          'sha256': sha(release_current)}}
    accept('release input preserves historical registry', lambda: validate_frozen_files(
        release_contracts, release_blobs, release_historical, release_base))
    altered = release_current.replace(b'mode = 2', b'mode = 3')
    bad_release = copy.deepcopy(release_contracts)
    bad_release['release_input']['sha256'] = sha(altered)
    reject('rewritten release input', 'changed release input registry', lambda: validate_frozen_files(
        bad_release, {RELEASE_INPUT: altered}, release_historical, release_base))
    migrated_manifest = copy.deepcopy(manifest)
    for family in migrated_manifest['families']:
        family['source_sha256'] = sha(migrated['control/control.go'])
    accept('manifest binds migrated inputs', lambda: validate_manifest(
        migrated_manifest, migrated_contracts, migrated))

    def rewrite_semantics(c, b):
        b['control/control.go'] = b['control/control.go'].replace(b'mode = 0', b'mode = 1')
        c['module_path_migration']['files']['control/control.go'] = sha(b['control/control.go'])

    for name, change, reason in [
        ('rewritten-history', lambda c, b: c['frozen_files'].update(
            {'control/control.go': sha(migrated['control/control.go'])}), 'changed frozen registry'),
        ('unbound-migration', lambda c, b: c.pop('module_path_migration'), 'changed frozen input'),
        ('wrong-module-path', lambda c, b: c['module_path_migration'].update(
            to='example.com/other'), 'changed module migration'),
        ('unknown-migration-file', lambda c, b: c['module_path_migration']['files'].update(
            {'unknown.go': sha(SOURCE)}), 'unknown migrated input'),
        ('stale-migration-hash', lambda c, b: c['module_path_migration']['files'].update(
            {'control/control.go': '0' * 64}), 'changed migration registry'),
        ('semantic-change', lambda c, b: b.update(
            {'control/control.go': b['control/control.go'].replace(b'mode = 0', b'mode = 1')}),
         'changed frozen input'),
        ('self-consistent-semantic-change', rewrite_semantics,
         'changed migration registry'),
    ]:
        invalid_contracts, invalid_blobs = copy.deepcopy(migrated_contracts), dict(migrated)
        change(invalid_contracts, invalid_blobs)
        reject(name, reason, lambda: validate_frozen_files(invalid_contracts, invalid_blobs, historical))
    for name, change, reason in [
        ('missing-family', lambda m: m['families'].pop(), 'missing or unexpected family'),
        ('duplicate-family', lambda m: m['families'].append(copy.deepcopy(m['families'][0])), 'duplicate family'),
        ('stale-source', lambda m: m['families'][0].update(source_sha256='0' * 64), 'stale source hash'),
        ('stale-oracle', lambda m: m['families'][0].update(oracle_sha256='0' * 64), 'stale oracle hash'),
        ('wrong-assertion', lambda m: m['families'][0].update(assertion='oracle: invented'), 'unknown oracle assertion'),
        ('missing-benign', lambda m: m['families'][0].pop('benign'), 'missing benign control'),
    ]:
        invalid = copy.deepcopy(manifest)
        change(invalid)
        (run / (name + '-manifest.json')).write_bytes(json_bytes(invalid))
        reject(name, reason, lambda: validate_manifest(invalid, contracts, blobs))
    valid = make_packet(run / 'valid', blobs, contracts, manifest, env)
    accept('executed original, benign and intended kill packet', lambda: validate_packet(*valid))
    f = manifest['families'][0]
    original_log = valid[1] / f['id'] / 'original.jsonl'
    raw = b'go: downloading example.com/control v1.0.0\n' + original_log.read_bytes()
    ok, reason = classify(raw, 0, False, f, 'original', f['assertion'])
    require(ok and reason == 'pass', 'download metadata rejected')
    results.append({'control': 'download notice with valid execution', 'accepted': True})
    for name, mutate, reason in [
        ('missing-packet-family', lambda p: p.update(families=[]), 'missing packet family'),
        ('stale-packet-source', lambda p: p['families'][0].update(source_sha256='0' * 64), 'stale source hash'),
        ('stale-packet-oracle', lambda p: p['families'][0].update(oracle_sha256='0' * 64), 'stale oracle hash'),
        ('stale-head', lambda p: p.update(head='obsolete-head'), 'stale packet head'),
        ('stale-checker', lambda p: p.update(checker_sha256='0' * 64), 'stale packet checker_sha256'),
        ('stale-manifest', lambda p: p.update(manifest_sha256='0' * 64), 'stale packet manifest_sha256'),
        ('changed-cwd', lambda p: p['families'][0]['runs']['mutant'].update(cwd='/wrong'), 'changed execution argv/cwd'),
        ('changed-argv', lambda p: p['families'][0]['runs']['mutant'].update(command=['true']), 'changed execution argv/cwd'),
        ('stale-log', lambda p: p['families'][0]['runs']['mutant'].update(log_sha256='0' * 64), 'stale log hash'),
    ]:
        invalid = copy.deepcopy(valid[0])
        mutate(invalid)
        (run / (name + '-packet.json')).write_bytes(json_bytes(invalid))
        reject(name, reason, lambda: validate_packet(invalid, *valid[1:]))
    for name, after, limit, reason in [
        ('compile-failure', 'const mode = (', 60, 'compile'),
        ('timeout', 'const mode = 3', 1, 'timeout'),
        ('unrelated-failure', 'const mode = 2', 60, 'unrelated failure'),
        ('missed-kill', 'const mode = +0', 60, 'unrelated failure'),
    ]:
        invalid = make_packet(run / name, blobs, contracts, manifest, env, after, limit)
        reject(name, reason, lambda: validate_packet(*invalid))
    # Independent JSON event fixtures exercise missing, skip and multiple failures.
    f = manifest['families'][0]
    def stream(actions):
        return b''.join(json_bytes(dict(Package='oraclefixtures/control', **e)).replace(b'\n', b'') + b'\n' for e in actions)
    for name, events, status, expected in [
        ('missing-test', [{'Action': 'pass'}], 0, 'missing test'),
        ('skipped-test', [{'Action': 'run', 'Test': f['test']}, {'Action': 'skip', 'Test': f['test']}], 0, 'skipped test'),
        ('unrelated-test', [{'Action': 'run', 'Test': 'TestOther'}], 1, 'unrelated test'),
        ('panic', [{'Action': 'output', 'Output': 'panic: broken'}], 1, 'unrelated failure'),
    ]:
        raw = stream(events)
        (run / (name + '.jsonl')).write_bytes(raw)
        ok, reason = classify(raw, status, False, f, 'mutant', f['assertion'])
        require(not ok and reason == expected, name + ': wrong classification ' + reason)
        results.append({'control': name, 'rejected': reason})
    (run / 'results.json').write_bytes(json_bytes({'optimized': not __debug__, 'controls': results}))
    print('PASS: ' + str(len(results)) + ' checker controls; evidence=' + str(run), flush=True)
    return 0
