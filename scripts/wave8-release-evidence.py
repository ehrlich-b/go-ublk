#!/usr/bin/env python3
"""Offline, read-only v0.3 evidence consumer. Never executes a supplied command.

Policy and candidate are immutable inputs. PASS describes a checked cell, never
an absent test or a synthetic fixture. Output directories must be new and private.
See tests/fixtures/wave8-release/README.md for formats and coordinator commands.
"""
import argparse
from collections import Counter
from decimal import Decimal
from functools import lru_cache
import hashlib
import json
import math
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
POLICY_FILE = ROOT / 'tests/fixtures/wave8-release/policy.json'
POLICY_SHA256 = 'a1ff58368887d5b6f60b8a7b649119a126e60541fb04cf16b6db850751c31147'
PASS, FAIL, UNRUN = 'PASS', 'FAIL', 'REQUIRED-UNRUN'
HASH = re.compile(r'[0-9a-f]{64}')
SHA = re.compile(r'[0-9a-f]{40}')
MAX_TEXT = 16 * 1024 * 1024


def sha(data):
    return hashlib.sha256(data).hexdigest()


def object_hash(value):
    return sha(json.dumps(value, sort_keys=True, separators=(',', ':')).encode())


def file_hash(path):
    h = hashlib.sha256()
    with path.open('rb') as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b''):
            h.update(chunk)
    return h.hexdigest()


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f'duplicate JSON key: {key}')
        result[key] = value
    return result


def loads(text):
    return json.loads(text, object_pairs_hook=unique_object,
                      parse_constant=lambda value: (_ for _ in ()).throw(ValueError(value)))


def gate(status, reason, **data):
    return dict(status=status, reason=reason, **data)


def combine(rows):
    statuses = [row['status'] for row in rows]
    return FAIL if FAIL in statuses else UNRUN if not statuses or UNRUN in statuses else PASS


def require(condition, message):
    if not condition:
        raise ValueError(message)


@lru_cache(maxsize=128)
def git_blob(pin, path):
    return subprocess.check_output(['git', '-C', str(ROOT), 'show', f'{pin}:{path}'])


def policy_input():
    require(file_hash(POLICY_FILE) == POLICY_SHA256, 'immutable policy input changed')
    policy = loads(POLICY_FILE.read_text())
    for row in policy['trace'].values():
        data = git_blob(policy['candidate_commit'], row['path'])
        require(sha(data) == row['sha256'], f"policy source hash changed: {row['path']}")
        require(row['anchor'] in data.decode().splitlines()[row['line'] - 1], 'policy trace moved')
    require(len(policy['selected_tests']) == 26 and len(set(policy['selected_tests'])) == 26,
            'selection must contain 26 unique candidate tests')
    require(set(policy['permitted_packet_skips']) <= set(policy['selected_tests']), 'skip outside selection')
    for scope, row in policy['scope_gates'].items():
        require(row['trace'] and all(name in policy['trace'] for name in row['trace']),
                f'untraced scope: {scope}')
    tree = subprocess.check_output(['git', '-C', str(ROOT), 'rev-parse',
                                   policy['candidate_commit'] + '^{tree}'], text=True).strip()
    require(tree == policy['candidate_git_tree'], 'candidate Git tree changed')
    required_cell_trace(policy)
    return policy


def eligibility(policy):
    """Extract the pinned source inventory without reading another clone's worktree."""
    pin = policy['candidate_commit']
    entries = subprocess.check_output(['git', '-C', str(ROOT), 'ls-tree', '-r', '-z', pin]).split(b'\0')
    files = {}
    with subprocess.Popen(['git', '-C', str(ROOT), 'cat-file', '--batch'],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE) as process:
        for entry in filter(None, entries):
            metadata, raw_name = entry.split(b'\t', 1)
            mode, kind, oid = metadata.split()
            require(mode in (b'100644', b'100755') and kind == b'blob', 'nonregular candidate source object')
            name = raw_name.decode()
            process.stdin.write(oid + b'\n')
            process.stdin.flush()
            header = process.stdout.readline().split()
            require(len(header) == 3 and header[:2] == [oid, b'blob'], 'source Git object unavailable')
            remaining = int(header[2])
            digest = hashlib.sha256()
            while remaining:
                chunk = process.stdout.read(min(remaining, 1024 * 1024))
                require(chunk, 'truncated source Git object')
                digest.update(chunk)
                remaining -= len(chunk)
            require(process.stdout.read(1) == b'\n', 'invalid Git object framing')
            files[name] = digest.hexdigest()
        process.stdin.close()
        require(process.wait() == 0, 'source Git inventory failed')
    return dict(schema=1, candidate=pin, git_tree=policy['candidate_git_tree'],
                source_sha256=object_hash(files), files=files, architecture=policy['architecture'],
                minimum_go=policy['minimum_go'], binaries={},
                required_cell_trace=required_cell_trace(policy),
                binaries_status=UNRUN, reason='Exact final-candidate executable hashes have not been supplied',
                policy_sha256=file_hash(POLICY_FILE))


class Snapshot:
    """Hash all regular inputs first, retaining the audit even after a parse failure.

    Never follows symlinks or extracts archives. Reading and a final hash scan
    detect changes during consumption. Large images are hashed, not loaded.
    """
    def __init__(self, root):
        self.root = Path(root).absolute()
        self.hashes, self.sizes, self.errors = {}, {}, []
        if self.root.is_symlink():
            self.errors.append('receipt root is a symlink')
        elif not self.root.exists():
            self.errors.append('receipt directory absent')
        elif not self.root.is_dir():
            self.errors.append('receipt root is not a directory')
        else:
            self._scan(self.root)

    def _scan(self, directory):
        try:
            require(not directory.is_symlink() and directory.resolve().is_relative_to(self.root.resolve()),
                    'directory path escaped receipt')
            entries = sorted(directory.iterdir())
        except (OSError, ValueError) as error:
            self.errors.append(f'{directory.relative_to(self.root)}: {error}')
            return
        for path in entries:
            name = path.relative_to(self.root).as_posix()
            if path.is_symlink():
                self.errors.append(f'symlink forbidden: {name}')
            elif path.is_dir():
                self._scan(path)
            elif path.is_file():
                try:
                    self.hashes[name] = file_hash(path)
                    self.sizes[name] = path.stat().st_size
                except OSError as error:
                    self.errors.append(f'{name}: {error}')
            else:
                self.errors.append(f'nonregular input: {name}')

    def path(self, name):
        require(isinstance(name, str) and name and '\\' not in name, 'invalid relative path')
        relative = PurePosixPath(name)
        require(not relative.is_absolute() and '..' not in relative.parts and
                relative.as_posix() == name and name != '.', f'unsafe relative path: {name}')
        path = self.root
        for part in relative.parts:
            path = path / part
            require(not path.is_symlink(), f'symlink forbidden: {name}')
        require(path.resolve().is_relative_to(self.root.resolve()), f'path escape: {name}')
        return path

    def read(self, name):
        path = self.path(name)
        if name not in self.hashes:
            raise FileNotFoundError(f'missing {name}')
        require(self.sizes[name] <= MAX_TEXT, f'text exceeds {MAX_TEXT} bytes: {name}')
        data = path.read_bytes()
        require(sha(data) == self.hashes[name], f'input changed during read: {name}')
        return data.decode()

    def json(self, name):
        return loads(self.read(name))

    def final(self):
        current = Snapshot(self.root)
        require(current.hashes == self.hashes and current.errors == self.errors,
                'input inventory changed during consumption')

    def audit(self):
        return dict(root=str(self.root), sha256=self.hashes, sizes=self.sizes, errors=self.errors)


def checked(function, *args):
    try:
        return function(*args)
    except FileNotFoundError as error:
        return gate(UNRUN, str(error))
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError, AttributeError) as error:
        return gate(FAIL, str(error))


def identity_gate(identity, expected):
    require(isinstance(identity, dict), 'candidate identity is not an object')
    for key in ('candidate', 'git_tree', 'source_sha256', 'files', 'architecture', 'policy_sha256'):
        require(identity.get(key) == expected[key], f'candidate identity differs: {key}')
    binaries = identity.get('binaries', {})
    require(isinstance(binaries, dict), 'binary identity must be an object')
    if not binaries:
        return gate(UNRUN, 'Final-candidate executable hashes absent')
    require({'ublk-loop', 'ublk-suite'} <= set(binaries), 'binary identity set incomplete')
    require(all(isinstance(v, str) and HASH.fullmatch(v) for v in binaries.values()), 'invalid executable SHA256')
    return gate(PASS, 'Immutable candidate source and explicitly supplied executable identities match')


def binding(row, identity):
    require(isinstance(row, dict) and isinstance(identity, dict), 'candidate binding is not an object')
    for key in ('candidate', 'git_tree', 'source_sha256', 'architecture', 'policy_sha256'):
        require(row.get(key) == identity.get(key), f'mixed candidate binding: {key}')
    if not identity.get('binaries'):
        raise FileNotFoundError('Expected final-candidate executable identities not supplied')
    require(isinstance(identity['binaries'], dict), 'binary identity is not an object')
    require(row.get('binaries') == identity['binaries'], 'mixed candidate binding: binaries')


def kernel_slot(release, slots):
    for slot in slots:
        pattern = (r'7\.3(?:\.0)?-rc3(?:[-+].*)?' if slot == '7.3-rc3' else
                   re.escape(slot) + (r'(?:\.\d+)?(?:[-+].*)?' if slot in ('6.8', '6.12', '7.0')
                                     else r'(?:[-+].*)?'))
        if re.fullmatch(pattern, release):
            return slot
    raise ValueError(f'kernel outside six named slots: {release}')


def parse_checksums(text):
    result = {}
    for line in text.splitlines():
        match = re.fullmatch(r'([0-9a-f]{64}) [ *](?:bin/)?([A-Za-z0-9_.-]+)', line)
        require(match is not None, 'malformed executable checksum row')
        digest, name = match.groups()
        require(name not in result, f'duplicate executable checksum: {name}')
        result[name] = digest
    require(set(result) == {'ublk-loop', 'ublk-suite'}, 'packet executable inventory incomplete')
    return result


def packet_metadata(snapshot, identity, slot, policy):
    require(snapshot.read('commit.txt').strip() == identity['candidate'], 'packet commit differs')
    fields = snapshot.read('kernel.txt').strip().split()
    require(len(fields) >= 4 and fields[0] == 'Linux', 'invalid uname metadata')
    require(kernel_slot(fields[2], policy['kernels']) == slot, 'wrong packet kernel slot')
    machine = {'amd64': 'x86_64', 'arm64': 'aarch64'}[identity['architecture']]
    require(machine in fields, 'native kernel architecture differs')
    go = re.fullmatch(r'go version go(\d+)\.(\d+)\.(\d+) linux/(amd64|arm64)', snapshot.read('go.txt').strip())
    require(go is not None and go[4] == identity['architecture'], 'native Go metadata missing or inconsistent')
    require((int(go[1]), int(go[2])) >= (1, 25), 'Go below declared minimum')
    require(snapshot.read('io-uring-disabled.txt').strip() in ('0', '1'), 'io_uring prerequisite evidence missing')
    binaries = parse_checksums(snapshot.read('binaries.sha256'))
    packet = snapshot.read('packet.log')
    exits = re.findall(r'^Packet exit=(\d+); receipts: .+$', packet, re.M)
    require(exits == ['0'], 'packet unsuccessful, partial, or duplicate finish')
    if not identity['binaries']:
        return gate(UNRUN, 'Expected final-candidate binary hashes absent; observed hashes cannot self-qualify', observed_binaries=binaries)
    require(isinstance(identity['binaries'], dict), 'binary identity is not an object')
    require(all(identity['binaries'].get(k) == v for k, v in binaries.items()), 'stale executable receipt')
    return gate(PASS, 'Candidate, native toolchain, kernel and executable identities match',
                kernel=fields[2], go_version='.'.join(go.groups()[:3]), binaries=binaries)


def suite_rows(text):
    rows = []
    for line in text.splitlines():
        require(line.startswith('{'), 'non-JSON suite row')
        row = loads(line)
        require(isinstance(row, dict), 'suite row is not an object')
        require(isinstance(row.get('test'), str), 'test name absent')
        require(row.get('status') in ('pass', 'skip', 'fail', 'error', 'timeout'), 'invalid suite status')
        duration = row.get('duration_s')
        require(type(duration) in (int, float) and math.isfinite(duration) and duration >= 0,
                'missing or invalid suite duration')
        rows.append(row)
    require(rows, 'zero suite results')
    require(len({r['test'] for r in rows}) == len(rows), 'duplicate suite results')
    return rows


def packet_suite(snapshot, policy):
    inventory = snapshot.read('suite-list.txt').splitlines()
    require(inventory and len(inventory) == len(set(inventory)), 'empty or duplicate suite inventory')
    expected = policy['selected_tests']
    require([n for n in inventory if n in expected] == expected, 'pinned mandatory inventory missing or reordered')
    rows = suite_rows(snapshot.read('suite.jsonl'))
    require([r['test'] for r in rows] == expected, 'missing, extra or reordered mandatory results')
    cells = {}
    for row in rows:
        name, status = row['test'], row['status']
        if status == 'skip':
            require(name in policy['permitted_packet_skips'], f'mandatory safety row skipped: {name}')
            require(isinstance(row.get('detail'), str) and row['detail'].startswith('kernel lacks '),
                    f'undocumented feature skip: {name}')
            cells[name] = gate(UNRUN, row['detail'])
        else:
            require(status == 'pass', f'safety result failed: {name}: {status}')
            cells[name] = gate(PASS, 'Explicit mandatory result', duration_s=row['duration_s'])
    return gate(PASS, 'All 26 mandatory/optional rows present; feature skips retain their own missing claims',
                cells=cells, counts=dict(Counter(r['status'] for r in rows)))


def go_log(text, required=()):
    require(not re.search(r'^--- (FAIL|SKIP): (?:' + '|'.join(map(re.escape, required or ['(?!)'])) + r')(?:\s|/|$)',
                          text, re.M), 'required model failed or skipped')
    require(not re.search(r'^FAIL(?:\s|$)|^--- FAIL:', text, re.M), 'Go test failure')
    passed = re.findall(r'^--- PASS: ([^\s/]+)(?:/[^\s]+)? \(', text, re.M)
    require(passed, 'zero Go tests; process exit does not qualify')
    require(all(name in passed for name in required), 'mandatory constructor/ownership/NOUNMAP/cleanup model absent')
    require(re.search(r'^PASS$|^ok\s', text, re.M), 'Go test invocation incomplete')
    return len(passed)


def packet_models(snapshot, policy):
    unit = go_log(snapshot.read('unit.log'), policy['required_model_tests'])
    race = go_log(snapshot.read('race.log'), policy['required_model_tests'])
    for name in policy['packet_fuzz']:
        log = snapshot.read(name + '.log')
        elapsed = [int(n) for n in re.findall(r'fuzz: elapsed: (\d+)s', log)]
        require(elapsed and max(elapsed) >= 15, f'{name}: truncated 15-second campaign')
        require(re.search(r'^PASS$', log, re.M) and
                re.search(r'fuzz:.*execs:\s*[1-9]\d*', log), f'{name}: no executed fuzz corpus')
        require('FAIL' not in log, f'{name}: failed fuzz invocation')
    return gate(PASS, 'Unit/race mandatory model rows and nonzero packet fuzz campaigns retained',
                unit_pass_rows=unit, race_pass_rows=race, fuzz_campaigns=len(policy['packet_fuzz']))


def packet_loop(snapshot, qualified):
    text = snapshot.read('packet.log')
    require(text.count('PASS loop mounted detach/crash recovery, acknowledged bytes and clean Close') == 1,
            'mounted detach/crash/clean-close summary absent or duplicate')
    counts = re.findall(r'^verified (\d+) acknowledged writes across both handoffs$', text, re.M)
    require(len(counts) == 1 and int(counts[0]) > 0, 'acknowledged writer made no verified progress')
    allocation = [(int(a), int(b)) for a, b in re.findall(r'^allocation retained: (\d+) -> (\d+) blocks$', text, re.M)]
    require(len(allocation) == (2 if qualified else 1) and all(a > 0 and b >= a for a, b in allocation),
            'allocation/guard result absent or deallocated')
    if qualified:
        require(text.count('PASS zero-copy forced ZERO_RANGE failure without deallocation') == 1,
                'zero-copy allocation fallback qualification missing')
    else:
        require(text.count('SKIP zero-copy allocation test: feature unavailable; no zero-copy qualification') == 1,
                'optional zero-copy skip summary missing')
    expected = 4 if qualified else 3
    logs = sorted(name for name in snapshot.hashes if re.fullmatch(r'loop-\d+\.log', name))
    resources = sorted(name for name in snapshot.hashes if re.fullmatch(r'loop-\d+-resources\.json', name))
    require(logs == [f'loop-{i}.log' for i in range(expected)], 'loop process log inventory incomplete')
    require(resources == [f'loop-{i}-resources.json' for i in range(expected)], 'loop resource inventory incomplete')
    pids = []
    for i in range(expected):
        row = snapshot.json(f'loop-{i}-resources.json')
        require(isinstance(row, dict), 'loop resource observation is not an object')
        require(all(type(row.get(k)) is int and row[k] > 0 for k in ('pid', 'fd_count', 'map_count')),
                'invalid loop resource observation')
        require('Press Ctrl+C' in snapshot.read(f'loop-{i}.log'), 'loop startup log absent')
        pids.append(row['pid'])
    require(len(set(pids)) == len(pids), 'duplicate loop PID')
    require('FAIL retains device' not in text, 'loop retained stuck resources')
    # Final process-exit assertion is after the printed summary in the existing
    # runner; packet exit=0 is necessary in addition to the concrete summaries.
    return gate(PASS, 'Mounted writer, guards, NOUNMAP and loop resource inventory checked',
                acknowledged_writes=int(counts[0]), initial_resources=expected,
                process_exit_evidence='pinned runner final assertion plus successful packet finish')


def packet_dmesg(snapshot):
    before, after, delta = (snapshot.read('dmesg-' + n + '.txt') for n in ('before', 'after', 'new'))
    require(after.startswith(before) and delta == after[len(before):], 'dmesg wrapped, partial or inconsistent')
    require(not re.search(r'BUG:|WARNING:|KASAN:|UBSAN:|Oops:|Kernel panic|I/O error.*ublkb|'
                          r'ublkb.*I/O error|blocked for more than|hung.task|soft lockup|'
                          r'general protection fault|refcount_t:|list_(?:add|del) corruption', delta, re.I),
            'new kernel warning/error; packet has no warning waiver')
    require(not snapshot.read('remaining-char.txt').strip() and not snapshot.read('remaining-block.txt').strip(),
            'device registration/block cleanup failed')
    return gate(PASS, 'Complete dmesg comparison and empty final device inventories')


def read_packet(directory, identity, slot, policy):
    snapshot = Snapshot(directory)
    cells = {'metadata': checked(packet_metadata, snapshot, identity, slot, policy),
             'suite': checked(packet_suite, snapshot, policy),
             'models': checked(packet_models, snapshot, policy),
             'dmesg_cleanup': checked(packet_dmesg, snapshot),
             'launcher_budget': checked(packet_provenance, snapshot, identity, policy)}
    qualification = checked(lambda: gate(PASS, 'zero-copy marker read', value=snapshot.read('zero-copy-qualified.txt').strip()))
    if qualification['status'] == PASS:
        suite = cells['suite'].get('cells', {})
        expected = all(suite.get(n, {}).get('status') == PASS for n in
                       ('features/zero-copy', 'features/zero-copy-close-under-load'))
        if qualification['value'] not in ('yes', 'no') or (qualification['value'] == 'yes') != expected:
            qualification = gate(FAIL, 'zero-copy qualification marker disagrees with both suite rows')
        cells['loop'] = checked(packet_loop, snapshot, expected)
    else:
        cells['loop'] = gate(UNRUN, 'zero-copy marker absent; loop qualification incomplete')
    cells['zero_copy_marker'] = qualification
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'Inputs unchanged'))[1])
    if snapshot.errors:
        cells['inventory'] = gate(FAIL if snapshot.hashes else UNRUN, '; '.join(snapshot.errors))
    return dict(format='v03-kernel-packet', kernel_slot=slot, status=combine(cells.values()), cells=cells,
                fixture_only='FIXTURE-ONLY.txt' in snapshot.hashes, original_evidence=snapshot.audit())


def support_scope(packets, policy, qualifications=None):
    def collect(name, extractor):
        cells = {slot: extractor(packets[slot]) if slot in packets else gate(UNRUN, 'Kernel receipt absent')
                 for slot in policy['kernels']}
        return gate(combine(cells.values()), name, kernels=cells)
    scopes = {}
    scopes['default_copy'] = collect('Default goroutine copy correctness on the six named kernels',
                                    lambda row: gate(row['status'], 'Full packet prerequisites and baseline safety'))
    for feature, names in [('zero_copy', ['features/zero-copy', 'features/zero-copy-close-under-load']),
                           ('quiesced_resize', ['features/resize'])]:
        def feature_cell(row, names=names):
            suite = row.get('cells', {}).get('suite', {})
            if suite.get('status') != PASS:
                return gate(suite.get('status', UNRUN), 'Suite unavailable/failed')
            parts = [suite['cells'][name] for name in names]
            status = combine(parts)
            if row['status'] == FAIL:
                status = FAIL
            elif row['status'] == UNRUN:
                status = UNRUN
            return gate(status, 'Claims narrowed only by documented feature skips', tests=names)
        scopes[feature] = collect(feature, feature_cell)
    scopes['mounted_detach_crash_cleanup'] = collect('Mounted lifecycle safety',
        lambda row: gate(combine([row.get('cells', {}).get(k, gate(UNRUN, 'Missing')) for k in
                                 ('metadata', 'loop', 'dmesg_cleanup')]), 'Mounted byte/resource checks'))
    scopes['constructor_models'] = collect('Models do not qualify real-kernel late outcomes',
        lambda row: gate(row.get('cells', {}).get('models', {}).get('status', UNRUN), 'Native model regressions'))
    scopes['constructor_kernel_fault_injection'] = gate(UNRUN,
        'Late START/END_RECOVERY, held-handler cleanup and pre-queue control failures need targeted kernel instrumentation')
    scopes['concurrent_resize'] = gate(UNRUN,
        'Unsupported by pinned MIGRATING.md; require caller quiescence; no online-resize claim')
    for name in ('minimum_go', 'native_arm64', 'broad_kernel_matrix', 'shipped_systemd', 'release_check'):
        scopes[name] = gate(UNRUN, 'Fresh same-candidate external qualification not supplied; historical results cannot renew this claim')
    minimum = [row for row in packets.values() if row['status'] == PASS and
               row.get('cells', {}).get('metadata', {}).get('go_version', '').startswith('1.25.')]
    if minimum:
        scopes['minimum_go'] = gate(PASS, 'Fresh native Go 1.25 packet includes build, unit/race/model and real-kernel results; extended release-check remains separate')
    if qualifications:
        admission = qualifications['cells'].get('admission')
        for name in ('native_arm64', 'broad_kernel_matrix', 'shipped_systemd', 'release_check', 'constructor_kernel_fault_injection'):
            scopes[name] = admission if admission and admission['status'] != PASS else qualifications['cells'][name]
    return dict(status=combine(scopes.values()), claims=scopes,
                default_dispatch=policy['default_dispatch'], inline_default=policy['inline_default'],
                experimental='RequestHandle, RequestHandlerFunc, WriteZeroesNoUnmapBackend, NonBlockingDeclarer, pool/auto/adaptive and advanced modes',
                policy_choice='Bryan must decide any supported-use restriction; none is silently selected')


def read_closeout(directory, manifest_path, identity, slot, policy):
    """Consume the old format with its frozen checker, never its guest runner.

    The old closeout has no mounted loop/systemd evidence. Keep that gate missing
    even when its unfiltered kernel suite and cleanup checks are valid.
    """
    snapshot = Snapshot(directory)
    cells = {}
    try:
        if snapshot.errors == ['receipt directory absent']:
            raise FileNotFoundError('Closeout directory not supplied')
        require(not snapshot.errors, '; '.join(snapshot.errors))
        manifest_path = Path(manifest_path)
        bundle = Snapshot(manifest_path.parent)
        require(not bundle.errors, '; '.join(bundle.errors))
        manifest = loads(bundle.read(manifest_path.name))
        require(manifest['candidate']['commit'] == identity['candidate'], 'closeout candidate differs')
        require(manifest['candidate']['files'] == identity['files'], 'closeout source differs')
        require(manifest['candidate']['tree_sha256'] == identity['source_sha256'], 'closeout source fingerprint differs')
        if not identity.get('binaries'):
            raise FileNotFoundError('Expected final-candidate executable identities not supplied')
        require(identity['binaries'] and manifest['binaries'] == identity['binaries'], 'closeout executable identities differ')
        # These are existing immutable local parsers, not code from the archive.
        from closeout_common import validate_manifest
        from check_closeout import check_kernel
        validate_manifest(manifest, manifest_path.parent)
        digest = bundle.hashes[manifest_path.name]
        require(bundle.read('manifest.sha256').split()[0] == digest, 'manifest digest differs')
        original = check_kernel(snapshot.root, slot, manifest, digest)
        require(snapshot.read('suite-list.log').splitlines() == suite_registry(policy),
                'closeout omitted or invented a pinned suite registration')
        go_log(snapshot.read('test-unit.log'), policy['required_model_tests'])
        go_log(snapshot.read('test-race.log'), policy['required_model_tests'])
        for name in ('queue.test', 'ublk.test', 'ublk-mem.test', 'ublk-loop.test'):
            go_log(snapshot.read(name + '.log'))
        rows = suite_rows(snapshot.read('suite.log'))
        chosen = {row['test']: row for row in rows}
        selected = {}
        for name in policy['selected_tests']:
            require(name in chosen, f'mandatory baseline missing: {name}')
            row = chosen[name]
            if row['status'] == 'skip':
                require(name in policy['permitted_packet_skips'] and row.get('detail', '').startswith('kernel lacks '),
                        f'mandatory safety skipped: {name}')
                selected[name] = gate(UNRUN, row['detail'])
            else:
                require(row['status'] == 'pass', f'mandatory safety failed: {name}')
                selected[name] = gate(PASS, 'Fresh unfiltered closeout row')
        cells.update(metadata=gate(PASS, 'Original hash-bound closeout contract validated'),
                     suite=gate(PASS, 'Full suite and 26 pinned selected cells validated', cells=selected),
                     models=gate(PASS, 'Nonzero unit/race/package logs and mandatory models'),
                     dmesg_cleanup=gate(PASS, 'Original full comparison and cleanup checker', diagnostics=original['diagnostics']),
                     loop=gate(UNRUN, 'Dispatch closeout does not supply the mounted v03-loop writer/resource packet'))
        bundle.final()
    except FileNotFoundError as error:
        cells['closeout'] = gate(UNRUN, str(error))
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError, AttributeError) as error:
        cells['closeout'] = gate(FAIL, str(error))
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'Inputs unchanged'))[1])
    return dict(format='dispatch-closeout', kernel_slot=slot, status=combine(cells.values()), cells=cells,
                original_evidence=snapshot.audit(), fixture_only='FIXTURE-ONLY.txt' in snapshot.hashes)


def notes_for_tag(changelog, history, tag):
    match = re.fullmatch(r'v(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+([0-9A-Za-z.-]+))?', tag)
    require(match is not None, 'invalid release tag')
    version = 'v' + '.'.join(match.groups()[:3])
    for text in (changelog, history):
        on, lines = False, []
        for line in text.splitlines():
            tokens = line.split()
            if len(tokens) >= 2 and tokens[0] == '##' and tokens[1] == version:
                on = True
                continue
            if on and line.startswith('## '):
                break
            if on:
                lines.append(line)
        notes = '\n'.join(lines).strip('\n')
        if notes.strip():
            return notes.replace('](/', '](https://ublk.ehrlich.dev/') + '\n'
    raise ValueError(f'empty release notes: {tag}')


def workflow_classification(workflow, tag):
    """Recognize the exact reviewed shell grammar; do not evaluate workflow code."""
    block = workflow.split('      - name: Publish release\n', 1)[1]
    require(block.count('gh release create ') == 1, 'publication command inventory changed')
    statements = ['flags=()', 'version="${GITHUB_REF_NAME%%+*}"', 'if [[ "$version" == *-* ]]; then',
                  'flags+=(--prerelease --latest=false)', 'fi',
                  'gh release create "$GITHUB_REF_NAME" --title "$GITHUB_REF_NAME" --notes-file notes.md --verify-tag "${flags[@]}"']
    run = block.split('        run: |\n', 1)[1]
    require([line.strip() for line in run.splitlines() if line.strip()] == statements,
            'unrecognized or incorrect prerelease/latest classification')
    require('test -s notes.md' in workflow, 'workflow permits empty release notes')
    notes_for_tag('## ' + tag.split('+')[0].split('-')[0] + '\nfixture\n', '', tag)
    preview = '-' in tag.split('+')[0]
    return dict(tag=tag, prerelease=preview, latest=False if preview else 'regular-release-default', verify_tag=True)


def notes_labels(notes, migration, features, dispatch, go_mod):
    require('goroutine' in notes.lower() and 'Go 1.25' in notes, 'default or minimum-Go label missing')
    require('Experimental APIs have no compatibility promise before v1.' in notes,
            'unqualified v1 API/compatibility claim')
    require('MIGRATING.md' in notes and 'Resize requires caller-quiesced I/O' in notes,
            'migration/resize restriction missing')
    for api in ('RequestHandle', 'RequestHandlerFunc', 'WriteZeroesNoUnmapBackend', 'NonBlockingDeclarer'):
        require(api in notes and api in migration, f'experimental API/migration missing: {api}')
    require('experimental' in features.lower() and 'Inline` defaults to\nfalse' in features,
            'feature support labels inconsistent')
    require('DispatchGoroutine DispatchMode = iota' in dispatch and '\ngo 1.25\n' in go_mod,
            'code default/minimum differs from notes')
    require(not re.search(r'\bv1 (?:ready|qualified|stable)|\bstable (?:API|ABI) guarantee', notes, re.I),
            'unqualified v1 claim')
    return gate(PASS, 'Migration restrictions and experimental/default/minimum labels agree with pinned code')


def release_mechanics(policy, events):
    pin = policy['candidate_commit']
    sources = {path: git_blob(pin, path).decode() for path in
               ('CHANGELOG.md', 'MIGRATING.md', 'docs/FEATURES.md', 'go.mod',
                'internal/queue/dispatch.go', '.github/workflows/release.yml', 'site/content/go-ublk/releases.md')}
    cells, notes = {}, {}
    for event in events:
        tag = event['ref_name']
        try:
            require(event.get('event') == 'push' and event.get('ref_type') == 'tag', 'event is not a tag push')
            require(event.get('candidate') == pin, 'saved event candidate differs')
            text = notes_for_tag(sources['CHANGELOG.md'], sources['site/content/go-ublk/releases.md'], tag)
            classification = workflow_classification(sources['.github/workflows/release.yml'], tag)
            require(classification['prerelease'] == event['expected_prerelease'] and
                    classification['latest'] == event['expected_latest'], 'saved event expected classification differs')
            notes[tag] = text
            cells[tag] = gate(PASS, 'Exact base-version notes and saved event classification checked',
                              notes_sha256=sha(text.encode()), classification=classification)
        except (ValueError, KeyError, IndexError, TypeError) as error:
            cells[tag] = gate(FAIL, str(error))
    require(events, 'no saved release events')
    stable = notes.get('v0.3.0', '')
    cells['labels'] = checked(notes_labels, stable, sources['MIGRATING.md'], sources['docs/FEATURES.md'],
                              sources['internal/queue/dispatch.go'], sources['go.mod'])
    if 'v0.3.0-rc.1' in notes:
        cells['rc_notes_identity'] = gate(PASS if notes['v0.3.0-rc.1'] == stable else FAIL,
                                         'RC must use exactly the stable base-version section')
    return dict(status=combine(cells.values()), cells=cells, notes=notes,
                publication=UNRUN + ': Bryan chooses and executes any tag or release')


def performance_header(performance, manifest, digest):
    require(isinstance(performance, dict) and isinstance(manifest, dict), 'performance metadata is not an object')
    from closeout_common import POLICY, schedule
    from check_closeout import binding as old_binding
    old_binding(performance, manifest, digest)
    require(performance.get('status') == 'COMPLETE' and performance.get('policy') == POLICY and
            performance.get('schedule') == schedule(), 'partial or changed performance window/schedule')
    require(performance.get('tree_sha256') == manifest['candidate']['tree_sha256'], 'performance source differs')
    require(performance.get('cpu_cleanup_verified') is True, 'CPU cleanup not verified')
    attestation = performance['attestation']
    require(isinstance(attestation, dict), 'performance attestation is not an object')
    require(attestation.get('quiet_window_confirmed') is True and
            isinstance(attestation.get('quiet_window_note'), str) and attestation['quiet_window_note'].strip(),
            'quiet matched window unconfirmed')
    require(kernel_slot(attestation['kernel_release'], ['6.12']) == '6.12' and
            attestation.get('performance_window_id'), 'performance kernel/window absent')
    groups = [attestation[name] for name in ('server_cpus', 'fio_cpus', 'assigned_cpus')]
    require(all(isinstance(g, list) and all(type(x) is int and x >= 0 for x in g) and len(g) == len(set(g))
                for g in groups), 'invalid CPU masks')
    server, fio, assigned = map(set, groups)
    require(len(server) >= 2 and len(fio) >= 2 and not server & fio and server | fio == assigned,
            'CPU geometry shared/unmatched')
    return gate(PASS, 'Quiet window, exact interleaving, source/binary binding and disjoint CPU geometry')


def fio_metrics(data, workload):
    require(isinstance(data, dict), 'fio data is not an object')
    jobs = data['jobs']
    require(isinstance(jobs, list), 'fio jobs are not an array')
    require(len(jobs) == workload['numjobs'], 'fio worker count differs')
    histogram, iops, ios = Counter(), 0.0, 0
    for job in jobs:
        require(isinstance(job, dict), 'fio job is not an object')
        require(job.get('error', 0) == 0, 'fio I/O error')
        options = dict(data.get('global options', {}), **job.get('job options', {}))
        expected = dict(rw=workload['rw'], bs=workload['bs'], iodepth=workload['iodepth'],
                        size=512 << 20, direct=1, ioengine='io_uring')
        if 'rwmixread' in workload:
            expected['rwmixread'] = workload['rwmixread']
        require(all(str(options.get(k)) == str(v) for k, v in expected.items()), 'raw fio geometry differs')
        directions = []
        for direction in ('read', 'write'):
            row = job.get(direction, {})
            total = row.get('total_ios', 0)
            require(type(total) is int and total >= 0, 'invalid completed I/O count')
            directions.append(total)
            if not total:
                continue
            runtime, rate = row['runtime'], row['iops']
            require(type(runtime) in (int, float) and math.isfinite(runtime) and runtime >= 14500,
                    'incomplete timed fio interval')
            require(type(rate) in (int, float) and math.isfinite(rate) and rate > 0 and
                    math.isclose(rate, total / (runtime / 1000), rel_tol=.005), 'rate/count/runtime mismatch')
            bins = row['clat_ns']['bins']
            require(isinstance(bins, dict) and bins and all(str(k).isdigit() and int(k) > 0 and
                    type(v) is int and v > 0 for k, v in bins.items()), 'raw tail histogram absent/invalid')
            require(sum(bins.values()) == total, 'tail histogram incomplete')
            for key, value in bins.items():
                histogram[int(key)] += value
            iops += rate
            ios += total
        read, write = directions
        require((workload['rw'] in ('read', 'randread') and read > 0 and write == 0) or
                (workload['rw'] in ('write', 'randwrite') and write > 0 and read == 0) or
                (workload['rw'] == 'randrw' and read > 0 and write > 0), 'raw direction semantics differ')
    require(ios > 0, 'zero completed I/O')
    quantiles = {}
    for name, fraction in [('p50_ns', .5), ('p99_ns', .99), ('p999_ns', .999)]:
        target, accumulated = math.ceil(ios * fraction), 0
        for latency, count in sorted(histogram.items()):
            accumulated += count
            if accumulated >= target:
                quantiles[name] = latency
                break
    return dict(iops=iops, total_ios=ios, **quantiles)


def cpu_metrics(cpu, ios):
    """No dynamic imports from supplied harnesses. Unknown snapshot schemas stay unrun.

    Original CPU helper sources/raw receipts were not staged on this row. Without
    that independent oracle a derived 'valid' field cannot qualify CPU cost. Fio
    count/geometry/tails and the fixed A/A schedule are still checked separately.
    """
    require(isinstance(cpu, dict), 'CPU observation is not an object')
    require(cpu.get('valid') is True, 'CPU interval marked invalid')
    require(isinstance(cpu.get('before'), dict) and isinstance(cpu.get('after'), dict), 'raw CPU snapshots absent')
    for key in ('elapsed_seconds', 'server_usr_seconds', 'server_sys_seconds', 'cgroup_system_seconds'):
        value = cpu.get(key)
        require(type(value) in (int, float) and math.isfinite(value) and value >= 0, 'invalid derived CPU accounting')
    require(cpu['elapsed_seconds'] > 0 and ios > 0, 'zero CPU interval or I/O count')
    return gate(UNRUN, 'Frozen independent CPU interval oracle was not staged; wrapper valid=true cannot substitute')


def read_performance(directory, manifest_path, identity):
    snapshot = Snapshot(directory)
    cells, samples = {}, []
    try:
        if snapshot.errors == ['receipt directory absent']:
            raise FileNotFoundError('Quiet matched performance directory not supplied')
        require(not snapshot.errors, '; '.join(snapshot.errors))
        bundle = Snapshot(Path(manifest_path).parent)
        require(not bundle.errors, '; '.join(bundle.errors))
        manifest = loads(bundle.read(Path(manifest_path).name))
        if not identity.get('binaries'):
            raise FileNotFoundError('Expected final-candidate executable identities not supplied')
        require(manifest['candidate']['commit'] == identity['candidate'] and
                manifest['candidate']['files'] == identity['files'] and
                manifest['candidate']['tree_sha256'] == identity['source_sha256'] and
                identity['binaries'] and manifest['binaries'] == identity['binaries'],
                'performance candidate/source/executable identity differs')
        from closeout_common import POLICY, WORKLOADS, schedule, variant_backend, validate_manifest
        from check_closeout import binding as old_binding
        validate_manifest(manifest, Path(manifest_path).parent)
        digest = bundle.hashes[Path(manifest_path).name]
        require(bundle.read('manifest.sha256').split()[0] == digest, 'performance manifest hash differs')
        performance = snapshot.json('performance.json')
        cells['header'] = performance_header(performance, manifest, digest)
        require(manifest.get('references'), 'pinned C/Rust binaries not supplied')
        expected_samples, timed_commands = set(), []
        cpu_rows = []
        for entry in schedule():
            prefix = f"runs/{entry['sequence']:03d}-{entry['implementation']}/"
            lifecycle = snapshot.json(prefix + 'run.json')
            backend = variant_backend(entry['implementation'])
            queues, depth = POLICY['geometry'][backend]
            semantics = 'null' if backend == 'null' else 'retaining-ram'
            require(all(lifecycle.get(k) == v for k, v in entry.items()), 'lifecycle reordered/partial')
            values = dict(status='stopped', cleanup_verified=True, cleanup_forced=False,
                          logical_block_bytes=512, effective_queues=queues, effective_depth=depth,
                          size_bytes=512 << 20, semantics=semantics)
            require(all(lifecycle.get(k) == v for k, v in values.items()), 'effective geometry/semantics or lifecycle cleanup differs')
            capacity = lifecycle['device_bytes']
            require(capacity == 512 << 20 or entry['implementation'] in ('ublksrv-null', 'libublk-rs-null') and
                    capacity == 250 << 30, 'unexpected reference backing capacity')
            if semantics == 'retaining-ram':
                require(lifecycle.get('precondition_verified') is True, 'retaining-device CRC precondition absent')
            for workload in WORKLOADS:
                name = prefix + workload['name'] + '.sample.json'
                expected_samples.add(name)
                meta = snapshot.json(name)
                old_binding(meta, manifest, digest)
                require(all(meta.get(k) == v for k, v in entry.items()), 'sample interleaving differs')
                values = dict(workload=workload['name'], runtime_seconds=15, numjobs=workload['numjobs'],
                              effective_queues=queues, effective_depth=depth, size_bytes=512 << 20,
                              logical_block_bytes=512, semantics=semantics, cpu_isolation='disjoint')
                require(all(meta.get(k) == v for k, v in values.items()), 'sample accepted geometry differs')
                attestation = performance['attestation']
                for key, group in [('server_cpus', 'server_cpus'), ('fio_cpus', 'fio_cpus'), ('cpu_budget', 'assigned_cpus')]:
                    mask = ','.join(map(str, sorted(attestation[group])))
                    require(meta.get(key) == mask, 'sample CPU mask differs')
                command = meta['command']
                require(Path(command[0]).name == 'fio', 'sample is not fio')
                flags = {}
                for argument in command[1:]:
                    require(argument.startswith('--') and '=' in argument, 'unexpected fio command shape')
                    key, value = argument[2:].split('=', 1)
                    require(key not in flags, 'duplicate fio option')
                    flags[key] = value
                required = dict(ioengine='io_uring', direct='1', thread='1', group_reporting='0', size=str(512 << 20),
                                time_based='1', runtime='15', ramp_time='0', randrepeat='1', randseed='20261010',
                                invalidate='1', allow_file_create='0', exitall_on_error='1', clat_percentiles='1',
                                lat_percentiles='0', percentile_list='50:99:99.9',
                                **{k: str(v) for k, v in workload.items() if k != 'name'})
                require(all(flags.get(k) == v for k, v in required.items()), 'fio command geometry/options differ')
                timed_commands.append(command)
                raw = {}
                for kind in ('fio', 'cpu'):
                    relative = meta[kind + '_file']
                    snapshot.path(relative)
                    raw_name = prefix + relative
                    require(snapshot.hashes.get(raw_name) == meta[kind + '_sha256'], 'raw fio/CPU hash differs')
                    raw[kind] = snapshot.json(raw_name)
                metrics = fio_metrics(raw['fio'], workload)
                cpu_rows.append(cpu_metrics(raw['cpu'], metrics['total_ios']))
                samples.append(dict(entry=entry, workload=workload['name'], metrics=metrics))
        actual = {name for name in snapshot.hashes if name.startswith('runs/') and name.endswith('.sample.json')}
        require(actual == expected_samples, 'extra/duplicate performance sample')
        journal = [loads(line) for line in snapshot.read('commands.jsonl').splitlines()]
        actual_timed = [row['command'] for row in journal if row['command'] and Path(row['command'][0]).name == 'fio' and
                        any(arg.startswith('--output=') and arg.endswith('.fio.json') for arg in row['command'])]
        require(actual_timed == timed_commands, 'command journal does not prove interleaved order')
        cells['raw_fio_geometry'] = gate(PASS, 'Schedule, actual geometry, raw rates, histograms and command journal checked', observations=len(samples))
        cells['cpu_oracle'] = gate(combine(cpu_rows), 'CPU raw helper oracle not staged; no CPU/parity claim')
        cells['aa_iops'] = checked(aa_iops, samples)
        cells['aa_latency'] = checked(aa_latency, samples)
        bundle.final()
    except FileNotFoundError as error:
        cells['performance_input'] = gate(UNRUN, str(error))
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError, ImportError, AttributeError) as error:
        cells['performance_input'] = gate(FAIL, str(error))
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'Inputs unchanged'))[1])
    return dict(status=combine(cells.values()), cells=cells, optional_for_release=True,
                parity_claim=False, default_dispatch='goroutine', original_evidence=snapshot.audit())


def aa_iops(samples):
    """Replay the existing pilot/max-RMS A/A rule on raw completed-I/O rates."""
    from closeout_common import CONTROLS, WORKLOADS, POLICY
    from check_closeout import gap
    floors = {}
    for control in CONTROLS:
        for workload in WORKLOADS:
            pairs = []
            for phase, rounds in [('calibration', [0]), ('measured', [1, 2, 3])]:
                for number in rounds:
                    values = []
                    for repeat in ('primary', 'control'):
                        rows = [s for s in samples if s['entry']['implementation'] == control and
                                s['entry']['phase'] == phase and s['entry']['round'] == number and
                                s['entry']['repeat'] == repeat and s['workload'] == workload['name']]
                        require(len(rows) == 1, 'A/A pair absent/duplicate')
                        value = rows[0]['metrics']['iops']
                        require(type(value) in (int, float) and math.isfinite(value) and value > 0, 'A/A nonpositive rate')
                        values.append(value)
                    pairs.append(gap(*values))
            floor = max(pairs[0], math.sqrt(sum(n * n for n in pairs[1:]) / 3))
            require(floor <= POLICY['max_noise_percent'], f'noisy A/A: {control}/{workload["name"]}: {floor:.6f}%')
            floors[control + '/' + workload['name']] = floor
    return gate(PASS, 'Raw IOPS A/A noise checked; latency/CPU parity still requires its independent oracle', floors_percent=floors)


def aa_latency(samples):
    floors = {}
    for metric in ('p50_ns', 'p99_ns', 'p999_ns'):
        mapped = [dict(sample, metrics=dict(sample['metrics'], iops=sample['metrics'][metric])) for sample in samples]
        result = aa_iops(mapped)
        floors.update({key + '/' + metric:value for key, value in result['floors_percent'].items()})
    return gate(PASS, 'Raw histogram latency A/A noise checked; independent CPU oracle still required', floors_percent=floors)


def decision(policy, identity, expected, packets, mechanics, performance=None, archives=None, qualifications=None):
    identity_result = checked(identity_gate, identity, expected)
    scope = support_scope(packets, policy, qualifications)
    correctness = gate(combine([identity_result] + [gate(row['status'], slot) for slot, row in packets.items()]),
                       'Fresh candidate correctness; six named kernel cells; never inherited historical matrix', kernels=packets)
    if identity_result['status'] != PASS:
        for name, row in scope['claims'].items():
            if row['status'] == PASS:
                scope['claims'][name] = gate(identity_result['status'], 'Same-candidate identity not admitted; raw parser result cannot qualify this claim', raw_status=PASS)
        scope['status'] = combine(scope['claims'].values())
    if set(packets) != set(policy['kernels']):
        correctness['status'] = FAIL
        correctness['reason'] = 'Missing or unexpected named kernel slots in decision inventory'
    elif any(row.get('kernel_slot') != slot for slot, row in packets.items()):
        correctness['status'] = FAIL
        correctness['reason'] = 'Parsed receipt slot does not match decision inventory slot'
    if performance is None:
        performance = gate(UNRUN, 'Quiet same-candidate matched performance not supplied',
                           optional_for_release=True, parity_claim=False, default_dispatch='goroutine')
    required_scope = ['default_copy', 'mounted_detach_crash_cleanup', 'constructor_models',
                      'constructor_kernel_fault_injection', 'minimum_go', 'native_arm64',
                      'broad_kernel_matrix', 'shipped_systemd', 'release_check']
    cells = dict(identity=identity_result, correctness=correctness, release_mechanics=mechanics)
    cells.update({name: scope['claims'][name] for name in required_scope})
    for i, archive in enumerate(archives or []):
        cells['archive_' + str(i)] = archive
    fixture_only = any(row.get('fixture_only') for row in packets.values()) or bool(qualifications and qualifications.get('fixture_only'))
    if qualifications:
        cells['supplemental_input_preservation'] = qualifications['cells']['input_preservation']
    if fixture_only:
        cells['fixture_contamination'] = gate(UNRUN, 'Synthetic fixtures certify the consumer only; never product acceptance')
    release = gate(combine(cells.values()), 'All retained correctness/ownership/support gates required; performance optional',
                   cells={name: dict(status=row['status'], reason=row.get('reason', 'See detailed verdict')) for name, row in cells.items()},
                   maintainer='Bryan decides policy/support scope and any tag or release')
    outcome = 'eligible-for-Bryan-decision' if release['status'] == PASS else 'HOLD'
    return dict(schema=1, candidate=identity, pinned_policy_sha256=file_hash(POLICY_FILE),
                consumer_only=True, fixture_only=fixture_only, outcome=outcome,
                correctness=correctness, performance=performance, support_scope=scope,
                release_mechanics=mechanics, release_policy=release,
                supplemental_qualifications=qualifications,
                missing_inputs=[gate(UNRUN, 'Sibling committed input not staged on this Mac', path=name)
                                for name in policy['unresolved_inputs']],
                next_operator_command='See coordinator-commands.md: offline, non-root make -j1 release-check on forge; root/kernel gates remain REQUIRED-UNRUN',
                product_acceptance='No kernel, native-Go, native-arm64, quiet-performance, release or publication claim follows from fixture tests')


def safe_out(path):
    path = Path(path).absolute()
    scratch = ROOT / '.scratch'
    require(path.resolve().is_relative_to(scratch.resolve()) and path.resolve() != scratch.resolve(),
            'output must be beneath this clone private .scratch')
    current = path
    while current != ROOT:
        require(not current.is_symlink(), 'output symlink forbidden')
        current = current.parent
    require(not path.exists(), 'output exists; preserve previous receipts and choose a new directory')
    path.mkdir(parents=True)
    return path


def write_json(path, value):
    path.write_text(json.dumps(value, sort_keys=True, indent=2) + '\n')


def report_text(result):
    candidate = result['candidate'] if isinstance(result['candidate'], dict) else {}
    lines = [result['outcome'] + ' — pinned v0.3 evidence decision', '',
             'Candidate: ' + str(candidate.get('candidate', 'NOT-SUPPLIED')),
             'Git tree: ' + str(candidate.get('git_tree', 'NOT-SUPPLIED')),
             'Source inventory SHA256: ' + str(candidate.get('source_sha256', 'NOT-SUPPLIED')),
             'Policy SHA256: ' + result['pinned_policy_sha256'], '',
             'Correctness: ' + result['correctness']['status'],
             'Performance: ' + result['performance']['status'] + ' (optional; no new parity claim)',
             'Support scope: ' + result['support_scope']['status'],
             'Release policy: ' + result['release_policy']['status'],
             'Default: goroutine; Inline=false; advanced/added APIs remain experimental.', '',
             'Missing or failing release cells:']
    for name, row in result['release_policy']['cells'].items():
        if row['status'] != PASS:
            lines.append('- ' + name + ': ' + row['status'] + ' — ' + row['reason'])
    for slot, row in result['correctness']['kernels'].items():
        lines.append('- Kernel ' + slot + ': ' + row['status'])
    lines.extend(['', 'A feature skip narrows only its documented feature; cleanup/recovery failure holds the candidate.',
                  'Constructor models do not qualify kernel late START/END_RECOVERY or pre-queue failures.',
                  'Concurrent resize remains unsupported; caller-quiesced resize is a separate claim.',
                  'Historical matrix/arm64 results and synthetic fixtures do not qualify this candidate.',
                  'The 27-minute packet cannot replace the broad matrix or shipped systemd gates.', '',
                  'Next exact operator commands: coordinator-commands.md.',
                  'Bryan decides support scope, any release or immutable tag. No such action was executed.', ''])
    return '\n'.join(lines)


def coordinator_commands(policy):
    return '''# Coordinator handoff — prepared commands only; not executed on this Mac

Candidate: ''' + policy['candidate_commit'] + '''. No Linux, root, kernel, systemd,
native arm64 or minimum-Go acceptance has run here. Do not use production hosts.
The consumer commits add evidence tooling; they do not silently repin the product
candidate. A newer candidate requires a new explicitly pinned policy/inventory,
new executable hashes and fresh receipts, never relabelled inherited results.

Forge: one coordinator-owned heavy lease, two threads, 12-core/17-GB shared host.
Prepare an independent carrier locally before workspace-write execution. The
following Git operations read the original .git and write only inside .scratch;
never remount/chmod the top-level .git. Substitute the actual clone path once:

```sh
CLONE="$HOME/repos/w8-go-ublk-release-evidence-20261011"
test ! -e "$CLONE/.scratch/carrier"
git clone --no-hardlinks "$CLONE" "$CLONE/.scratch/carrier"
CARRIER="$CLONE/.scratch/carrier"
git -C "$CARRIER" checkout codex/wave8-go-ublk-release-evidence-20261011
git clone --no-hardlinks --no-checkout "$CARRIER" "$CARRIER/.scratch/candidate"
git -C "$CARRIER/.scratch/candidate" checkout --detach ''' + policy['candidate_commit'] + '''
```

Before the worker, the coordinator stages native Go 1.25.x plus gcc and a private
copy of the matching golang.org/x/sys v0.28.0 module cache at
carrier/.scratch/candidate/.scratch/gomod. These are preparation requirements,
not permission for worker network/toolchain downloads. No shared writable cache
or symlink. Do not run `make deps`, `make tidy`, `make all`, VM targets or devices.

Exact offline Linux non-root commands, inside the single heavy lease:

```sh
cd "$CARRIER/.scratch/candidate"
CANDIDATE_ROOT="$PWD"
mkdir -p .scratch/tmp .scratch/go-build .scratch/gomod .scratch/gopath .scratch/go-tmp .scratch/nonroot
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOTELEMETRY=off
export GOFLAGS=-p=2 GOMAXPROCS=2
export GOCACHE="$CANDIDATE_ROOT/.scratch/go-build"
export GOMODCACHE="$CANDIDATE_ROOT/.scratch/gomod"
export GOPATH="$CANDIDATE_ROOT/.scratch/gopath"
export GOTMPDIR="$CANDIDATE_ROOT/.scratch/go-tmp"
export TMPDIR="$CANDIDATE_ROOT/.scratch/tmp"
export PYTHONDONTWRITEBYTECODE=1 npm_config_offline=true
export npm_config_cache="$CANDIDATE_ROOT/.scratch/npm"
test "$(id -u)" -ne 0
test -z "$(git status --porcelain)"
git rev-parse HEAD > .scratch/nonroot/commit.txt
git rev-parse 'HEAD^{tree}' > .scratch/nonroot/tree.txt
uname -a > .scratch/nonroot/kernel.txt
GOTOOLCHAIN=local go version > .scratch/nonroot/go.txt
# Review go.txt first: native Linux Go 1.25.x is required for minimum-Go qualification.
# Existing target: formatting, vet, all unit/race tests, four 60-second
# UAPI/engine fuzz campaigns and suite compilation. No suite/device execution.
nice -n 15 make -j1 release-check > .scratch/nonroot/release-check.log 2>&1
sha256sum bin/ublk-suite > .scratch/nonroot/binaries.sha256
```

Retain the exact process exit/deadline alongside these logs; inspect actual test
counts and the 14 required model names in policy.json. Missing/skipped/zero-test
cells remain REQUIRED-UNRUN or FAIL. Compilation is never kernel acceptance.
Do not rerun an unchanged green gate or restart a timed-out job automatically.

Run the consumer's Python gates from the carrier independently, offline:

```sh
cd "$CARRIER"
mkdir -p .scratch/tmp .scratch/go-build .scratch/gomod .scratch/gopath .scratch/go-tmp .scratch/npm
PYTHONDONTWRITEBYTECODE=1 TMPDIR="$CARRIER/.scratch/tmp" nice -n 15 python3 -B -m unittest discover -s tests -p 'test_wave8_release*.py' -v
PYTHONDONTWRITEBYTECODE=1 TMPDIR="$CARRIER/.scratch/tmp" nice -n 15 python3 -B scripts/wave8-release-evidence.py fixture --out .scratch/forge-fixture-evidence
```

The original root packet and its full plan are pinned at docs/V03-KERNEL-TEST-PLAN.md;
this worker did not run their embedded commands. Root/kernel ublk acceptance is
REQUIRED-UNRUN on all six named kernels: 6.8, 6.12, 7.0, 7.2.6, 7.2.9, 7.3-rc3.
The bounded packet also leaves the broad mainline/distro matrix, native arm64,
shipped systemd shutdown/reboot, and instrumented late constructor outcomes
REQUIRED-UNRUN. The coordinator prepares isolated disposable state; Bryan
chooses whether and when to execute root/device acceptance. No command here
activates a device, runs a guest, publishes, tags or changes a runtime.

Stage supplied immutable packets under carrier/.scratch/supplied/<kernel-slot>/.
Supply independently recorded exact expected executable identities in identity.json
(the eligibility command emits the source inventory template with binaries empty).
Never promote observed stale hashes to expected hashes to make a receipt pass.

```sh
cd "$CARRIER"
python3 -B scripts/wave8-release-evidence.py evaluate --identity .scratch/identity.json --receipts .scratch/supplied --out .scratch/supplied-decision
```

For a dispatch archive, add --closeout-manifest with its immutable manifest.json.
The consumer only calls existing read-only correctness parsers. It never imports
or executes a supplied harness; absent independent CPU raw accounting oracle
keeps CPU/performance parity REQUIRED-UNRUN. The dispatch archive does not prove
mounted loop or shipped systemd acceptance.

After any coherent carrier changes, commit only in the carrier. Leave
<clone>/.scratch/wave8-15.bundle and handoff.json containing base/upstream/final
full SHA, exact diff, bundle SHA256, gate receipts and missing gates. Validate with
`git bundle verify` before handoff. No push, tag, merge, PR or release action.
'''


def write_decision(out, result, policy):
    write_json(out / 'decision.json', result)
    (out / 'decision.md').write_text(report_text(result))
    (out / 'coordinator-commands.md').write_text(coordinator_commands(policy))
    for tag, notes in result['release_mechanics'].get('notes', {}).items():
        (out / (tag + '-notes.md')).write_text(notes)
    (out / 'policy.json').write_bytes(POLICY_FILE.read_bytes())
    hashes = {path.name: file_hash(path) for path in sorted(out.iterdir()) if path.is_file()}
    write_json(out / 'report-hashes.json', hashes)


def load_packets(root, identity, policy, closeout_manifest=None):
    result = {}
    for slot in policy['kernels']:
        directory = Path(root) / slot
        if closeout_manifest and (directory / 'receipt.json').exists():
            result[slot] = read_closeout(directory, closeout_manifest, identity, slot, policy)
        else:
            result[slot] = read_packet(directory, identity, slot, policy)
    unexpected = {path.name for path in Path(root).iterdir() if path.is_dir()} - set(policy['kernels']) if Path(root).exists() else set()
    if unexpected:
        result['unexpected'] = dict(status=FAIL, cells={'inventory': gate(FAIL, 'Unexpected kernel directories: ' + ', '.join(sorted(unexpected)))})
    return result


def materialize_fixture(directory, identity, slot, policy):
    fixture = loads((ROOT / 'tests/fixtures/wave8-release/packet.json').read_text())
    require(fixture.get('fixture_only') is True, 'fixture label absent')
    directory.mkdir(parents=True)
    contents = {'FIXTURE-ONLY.txt': 'Synthetic consumer fixture; never product acceptance.\n',
                'commit.txt': identity['candidate'] + '\n',
                'kernel.txt': fixture['kernel'].replace('6.12.111+deb13-cloud-amd64', slot),
                'go.txt': fixture['go'], 'io-uring-disabled.txt': '0\n',
                'binaries.sha256': ''.join(f'{value}  bin/{name}\n' for name, value in identity['binaries'].items()),
                'suite-list.txt': '\n'.join(fixture['suite']) + '\n',
                'suite.jsonl': ''.join(json.dumps(dict(test=name, status='pass', duration_s=.01)) + '\n' for name in fixture['suite']),
                'packet.log': fixture['packet_log'], 'dmesg-before.txt': fixture['dmesg_before'],
                'dmesg-after.txt': fixture['dmesg_before'] + fixture['dmesg_new'], 'dmesg-new.txt': fixture['dmesg_new'],
                'remaining-char.txt': '', 'remaining-block.txt': '', 'zero-copy-qualified.txt': 'yes'}
    for name in ('unit.log', 'race.log'):
        contents[name] = ''.join(f'--- PASS: {test} (0.01s)\n' for test in fixture['model_passes']) + 'PASS\nok fixture 0.2s\n'
    for name in fixture['fuzz_targets']:
        contents[name + '.log'] = fixture['fuzz_log']
    for i, row in enumerate(fixture['loop_resources']):
        contents[f'loop-{i}.log'] = 'FIXTURE-ONLY: Press Ctrl+C\n'
        contents[f'loop-{i}-resources.json'] = json.dumps(row) + '\n'
    provenance = {key: identity[key] for key in
                  ('candidate', 'git_tree', 'source_sha256', 'architecture', 'binaries', 'policy_sha256')}
    provenance.update(schema=1, status='COMPLETE', returncode=0, elapsed_seconds=270,
                      deadline_seconds=1620, disposable=True, source_clean=True, native=True,
                      runner_sha256=policy['trace']['kernel_runner']['sha256'],
                      loop_runner_sha256=policy['trace']['loop_runner']['sha256'])
    contents['packet-provenance.json'] = json.dumps(provenance) + '\n'
    for name, text in contents.items():
        (directory / name).write_text(text)


def fixture_command(out, policy, expected, mechanics):
    identity = dict(expected, binaries={'ublk-loop': sha(b'FIXTURE loop'), 'ublk-suite': sha(b'FIXTURE suite')})
    packets = {}
    for slot in policy['kernels']:
        path = out / 'fixture-only' / slot
        materialize_fixture(path, identity, slot, policy)
        packets[slot] = read_packet(path, identity, slot, policy)
        require(packets[slot]['status'] == PASS, f'complete parser fixture failed: {slot}')
    different = dict(identity, binaries=dict(identity['binaries'], **{'ublk-loop': sha(b'FIXTURE looQ')}))
    stale = read_packet(out / 'fixture-only/6.12', different, '6.12', policy)
    require(stale['cells']['metadata']['status'] == FAIL, 'one-byte different binary must invalidate inherited receipt')
    empty = load_packets(out / 'actual-receipts-not-supplied', expected, policy)
    actual = decision(policy, expected, expected, empty, mechanics)
    synthetic = decision(policy, identity, expected, packets, mechanics)
    require(synthetic['outcome'] == 'HOLD' and synthetic['fixture_only'], 'fixture contaminated release eligibility')
    fixture_archive(out / 'fixture-only', identity, policy)
    archive = validate_archive(out / 'fixture-only', identity, policy)
    require(archive['status'] == PASS, 'complete supplied-data archive fixture failed')
    missing_root = out / 'archive-fixture-missing-kernel'
    shutil.copytree(out / 'fixture-only', missing_root)
    (missing_root / '6.8/commit.txt').unlink()
    missing = validate_archive(missing_root, identity, policy)
    require(missing['status'] == FAIL, 'missing kernel archive reference must fail')
    stale_archive = validate_archive(out / 'fixture-only', different, policy)
    require(stale_archive['status'] == FAIL, 'stale binary archive receipt must fail')
    write_json(out / 'archive-fixture-verdicts.json', dict(status=PASS, complete=archive,
               missing_kernel=missing, stale_binary=stale_archive, product_acceptance=UNRUN))
    history = historical_replay(policy)
    write_json(out / 'historical-arithmetic.json', history)
    actual['historical_arithmetic'] = history
    write_json(out / 'fixture-verdicts.json', dict(status=PASS, scope='consumer fixtures only',
        complete_packets=6, mandatory_suite_rows=156, unit_model_rows=84, race_model_rows=84,
        same_candidate='parser accepts complete fixture', different_one_byte_candidate=stale,
        synthetic_decision=synthetic, product_acceptance=UNRUN))
    write_decision(out, actual, policy)
    return actual


def required_cell_trace(policy):
    """Resolve every concrete packet/model cell back to its committed definition."""
    pin, result = policy['candidate_commit'], {}
    paths = ['test/suite/tests_io.go', 'test/suite/tests_lifecycle.go', 'test/suite/tests_v1.go']
    for name in policy['selected_tests']:
        needle = '"' + name + '"'
        if name.startswith('io/integrity/'):
            needle = '"' + name.rsplit('/', 1)[1] + '"'
        matches = []
        for path in paths:
            data = git_blob(pin, path)
            for number, line in enumerate(data.decode().splitlines(), 1):
                if needle in line:
                    matches.append(dict(path=path, line=number, sha256=sha(data)))
        require(matches, f'untraced mandatory suite cell: {name}')
        result[name] = matches
    model_paths = ['constructor_ownership_test.go', 'pending_stop_test.go',
                   'internal/queue/adapter_flags_test.go', 'internal/queue/engine_test.go',
                   'examples/ublk-loop/nounmap_test.go', 'examples/ublk-loop/shutdown_test.go',
                   'internal/queue/startup_test.go']
    for name in policy['required_model_tests']:
        matches = []
        for path in model_paths:
            data = git_blob(pin, path)
            for number, line in enumerate(data.decode().splitlines(), 1):
                if 'func ' + name + '(' in line:
                    matches.append(dict(path=path, line=number, sha256=sha(data)))
        require(len(matches) == 1, f'missing/ambiguous mandatory model cell: {name}')
        result[name] = matches
    return result


def packet_provenance(snapshot, identity, policy):
    """A coordinator timing sidecar fills the old runner's unrecorded deadline.

    This does not alter the old raw packet format or manufacture a runtime.
    Without the sidecar the budget/launcher gate is REQUIRED-UNRUN.
    """
    row = snapshot.json('packet-provenance.json')
    binding(row, identity)
    require(row.get('schema') == 1 and row.get('status') == 'COMPLETE' and row.get('returncode') == 0,
            'incomplete/failed packet launcher provenance')
    require(row.get('runner_sha256') == policy['trace']['kernel_runner']['sha256'] and
            row.get('loop_runner_sha256') == policy['trace']['loop_runner']['sha256'], 'packet runner identity differs')
    duration = row.get('elapsed_seconds')
    require(type(duration) in (int, float) and math.isfinite(duration) and 0 < duration <= policy['packet_deadline_seconds'],
            'packet overall deadline exceeded or not measured')
    require(row.get('deadline_seconds') == policy['packet_deadline_seconds'] and row.get('disposable') is True,
            'wrong packet budget or missing disposable attestation')
    require(row.get('source_clean') is True and row.get('native') is True, 'dirty source or non-native packet')
    return gate(PASS, 'Supplemental same-candidate launcher/runner/native/deadline provenance checked', elapsed_seconds=duration)


def validate_archive(directory, identity, policy):
    """Validate a supplied directory archive without extraction or execution.

    Input SHA256s are gathered before parsing archive.json and are returned on
    every error path. No missing file, kernel or stale binary is silently erased.
    """
    snapshot = Snapshot(directory)
    cells = {}
    if not snapshot.hashes and snapshot.errors == ['receipt directory absent']:
        cells['archive'] = gate(UNRUN, 'Supplied-data archive not staged')
    else:
        try:
            require(not snapshot.errors, '; '.join(snapshot.errors))
            manifest = snapshot.json('archive.json')
            require(isinstance(manifest, dict), 'archive manifest is not an object')
            require(manifest.get('schema') == 1, 'unsupported archive schema')
            cells['candidate'] = checked(lambda: (binding(manifest['binding'], identity),
                                                   gate(PASS, 'Expected same-candidate source/binary binding'))[1])
            files = manifest['files']
            require(isinstance(files, dict) and files, 'empty archive file inventory')
            require('archive.json' not in files, 'archive manifest must not hash itself')
            errors = []
            for name, digest in files.items():
                try:
                    snapshot.path(name)
                    require(isinstance(digest, str) and HASH.fullmatch(digest), 'invalid digest')
                    require(snapshot.hashes.get(name) == digest, 'missing/changed referenced file')
                except (ValueError, OSError) as error:
                    errors.append(f'{name}: {error}')
            actual = set(snapshot.hashes) - {'archive.json'}
            errors.extend('unreferenced file: ' + name for name in sorted(actual - set(files)))
            cells['files'] = gate(FAIL if errors else PASS, '; '.join(errors) if errors else 'Every supplied file hash verified',
                                  referenced_files=len(files), observed_files=len(actual))
            kernels = manifest['kernels']
            require(isinstance(kernels, dict), 'kernel mapping is not an object')
            require(set(kernels) == set(policy['kernels']), 'archive is missing or duplicating a required kernel slot')
            paths = []
            kernel_cells = {}
            for slot, name in kernels.items():
                path = snapshot.path(name)
                require(path.is_dir(), f'kernel directory missing: {slot}')
                require(path != snapshot.root and not any(path.is_relative_to(previous) or previous.is_relative_to(path)
                                                        for previous in paths), 'duplicate/overlapping kernel directories')
                paths.append(path)
                if (path / 'receipt.json').exists():
                    receipt = snapshot.json(name + '/receipt.json')
                    # Actual original closeout binding names differ from the
                    # supplied-data archive wrapper; validate both explicitly.
                    require(receipt.get('candidate') == identity['candidate'] and
                            receipt.get('tree_sha256') == identity['source_sha256'] and
                            receipt.get('binaries') == identity['binaries'], 'stale closeout candidate/source/binary')
                    require(receipt.get('kernel_slot') == slot, 'closeout kernel slot differs')
                    kernel_cells[slot] = gate(PASS, 'Closeout identity reference checked; full correctness consumer remains separate')
                else:
                    kernel_cells[slot] = checked(packet_metadata, Snapshot(path), identity, slot, policy)
            cells['kernels'] = gate(combine(kernel_cells.values()), 'Referenced six-kernel metadata checked', cells=kernel_cells)
        except FileNotFoundError as error:
            cells['archive'] = gate(UNRUN, str(error))
        except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError) as error:
            cells['archive'] = gate(FAIL, str(error))
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'All original bytes/inventory unchanged'))[1])
    return dict(status=combine(cells.values()), cells=cells, original_evidence=snapshot.audit(),
                correctness_claim=False, scope='Archive/hash admission only; does not substitute for test results')


def reject_rounded_parity(go_iops, reference_iops, claims_meets_bound):
    go_iops, reference_iops = Decimal(go_iops), Decimal(reference_iops)
    require(go_iops.is_finite() and reference_iops.is_finite() and go_iops > 0 and reference_iops > 0,
            'nonpositive/nonfinite benchmark mean')
    if claims_meets_bound:
        require(go_iops >= reference_iops, 'rounded parity claim violates exact >= reference bound')
    return dict(ratio=str(go_iops / reference_iops), delta_iops=str(go_iops - reference_iops),
                deficit_percent=str((reference_iops - go_iops) / reference_iops * 100),
                meets_reference_bound=go_iops >= reference_iops)


def historical_replay(policy):
    row = policy['trace']['historical']
    data = git_blob(policy['candidate_commit'], row['path'])
    require(sha(data) == row['sha256'], 'historical published receipt changed')
    text = data.decode()
    wanted = {('go-ublk-null-inline', '4k-randread'), ('libublk-rs-null', '4k-randread'),
              ('go-ublk', '128k-read'), ('go-ublk-inline', '128k-read'),
              ('go-ublk', '128k-write'), ('go-ublk-inline', '128k-write')}
    found = {}
    for number, line in enumerate(text.splitlines(), 1):
        columns = [part.strip() for part in line.split('|')[1:-1]]
        if len(columns) < 15:
            continue
        key = columns[0], columns[4]
        if key not in wanted:
            continue
        require(key not in found, 'duplicate historical comparison row')
        require(columns[2] == '2/64' and columns[5] == '3', 'historical accepted geometry/N differs')
        value = columns[6].split(' ± ')[0]
        require(Decimal(value).is_finite() and Decimal(value) > 0, 'invalid historical mean')
        found[key] = dict(iops=value, source_line=number, accepted_geometry=columns[2],
                          semantics=columns[3], measured_primary_rounds=int(columns[5]))
    require(set(found) == wanted, 'historical comparison rows absent')
    go = found['go-ublk-null-inline', '4k-randread']['iops']
    rust = found['libublk-rs-null', '4k-randread']['iops']
    comparison = reject_rounded_parity(go, rust, False)
    integer_comparison = reject_rounded_parity('750904', '751428', False)
    losses = {}
    for workload in ('128k-read', '128k-write'):
        before = Decimal(found['go-ublk', workload]['iops'])
        after = Decimal(found['go-ublk-inline', workload]['iops'])
        losses[workload] = dict(goroutine_iops=str(before), inline_iops=str(after),
                               loss_percent=str((before - after) / before * 100),
                               default_change_supported=False)
    info = policy['trace']['historical_manifest']
    raw_manifest = git_blob(policy['candidate_commit'], info['path'])
    require(sha(raw_manifest) == info['sha256'], 'historical manifest changed')
    manifest = loads(raw_manifest.decode())
    require(manifest['config']['quiet_window_confirmed'] is False, 'unexpected historical quiet evidence')
    return dict(status=PASS, scope='Independent arithmetic replay of published historical means only',
                source_sha256=row['sha256'], manifest_sha256=info['sha256'], receipt_storage_commit=policy['candidate_commit'],
                precision='Published two-decimal means; original per-run raw samples not staged; no new measured run',
                original_rows={'/'.join(key): value for key, value in found.items()},
                null_4k_comparison=comparison, integer_750904_vs_751428=integer_comparison,
                strict_reference_bound=gate(FAIL, 'Go mean is strictly below Rust; rounding cannot turn it into >= parity'),
                current_candidate_parity=gate(UNRUN, 'Historical source/executable/window cannot qualify this candidate'),
                quiet_window_confirmed=False, ram_regressions=losses, default_dispatch='goroutine',
                new_performance_claim=False)


def fixture_archive(root, identity, policy):
    """Seal a synthetic archive after every raw fixture is materialized."""
    snapshot = Snapshot(root)
    manifest = dict(schema=1, binding={key: identity[key] for key in
                    ('candidate', 'git_tree', 'source_sha256', 'architecture', 'binaries', 'policy_sha256')},
                    files=snapshot.hashes, kernels={slot: slot for slot in policy['kernels']}, fixture_only=True)
    write_json(root / 'archive.json', manifest)
    return manifest


def suite_registry(policy):
    """Resolve the two fixed registration loops in the pinned suite source."""
    names = []
    for path in ('test/suite/tests_io.go', 'test/suite/tests_lifecycle.go', 'test/suite/tests_v1.go'):
        source = git_blob(policy['candidate_commit'], path).decode()
        for line in source.splitlines():
            match = re.search(r'\bregister\("([^"]+)"(.*)', line)
            if not match:
                continue
            prefix, rest = match.groups()
            if rest.startswith('+c.name'):
                require(prefix == 'io/integrity/', 'unknown dynamic suite registration')
                table = source.split('func init() {', 1)[1].split('register(', 1)[0]
                values = re.findall(r'\{"([^"]+)",', table)
                require(len(values) == 5, 'integrity registration table changed')
                names.extend(prefix + name for name in values)
            elif rest.startswith('+m.name'):
                require(prefix == 'features/integrity-', 'unknown dynamic suite registration')
                table = source.split('for _, m := range []struct', 1)[1].split('register(', 1)[0]
                values = re.findall(r'\{"([^"]+)",', table)
                require(len(values) == 6, 'feature registration table changed')
                names.extend(prefix + name for name in values)
            else:
                require(rest.startswith(','), 'unknown suite registration expression')
                names.append(prefix)
    require(len(names) >= 60 and len(names) == len(set(names)), 'full pinned suite inventory incomplete')
    require([name for name in names if name in policy['selected_tests']] == policy['selected_tests'],
            'selected inventory differs from pinned full registration order')
    return names


def qualification_release_check(snapshot, row, identity, policy):
    entries = row['commands']
    expected = ['format', 'vet', 'unit', 'race'] + policy['release_fuzz'] + ['suite-build']
    require([entry['gate'] for entry in entries] == expected, 'release-check commands missing, duplicate or reordered')
    require(row.get('status') == 'COMPLETE' and row.get('native') is True, 'release-check partial or non-native')
    for entry in entries:
        require(entry.get('returncode') == 0 and type(entry.get('elapsed_seconds')) in (int, float) and
                math.isfinite(entry['elapsed_seconds']) and entry['elapsed_seconds'] > 0, 'failed or unmeasured release-check command')
        command = entry.get('command')
        require(isinstance(command, list) and command and all(isinstance(value, str) for value in command),
                'release-check command journal absent')
        if entry['gate'] == 'format':
            require(command[:2] == ['gofmt', '-l'] and set(command[2:]) ==
                    {name for name in identity['files'] if name.endswith('.go')}, 'format command does not cover pinned Go source')
        elif entry['gate'] == 'vet':
            require(command == ['go', 'vet', './...'], 'vet command differs')
        elif entry['gate'] in ('unit', 'race', 'suite-build'):
            target = {'unit':'test-unit', 'race':'test-race', 'suite-build':'suite'}[entry['gate']]
            require(command == ['make', '-j1', target], 'release make target differs')
        else:
            package = './internal/queue' if entry['gate'] == 'FuzzEngine' else './internal/uapi'
            require(command == ['go','test','-p=2','-parallel=2','-run=^$',
                                '-fuzz=^' + entry['gate'] + '$','-fuzztime=60s',package], 'release fuzz command differs')
        log = snapshot.read(entry['log'])
        if entry['gate'] in ('unit', 'race'):
            go_log(log, policy['required_model_tests'])
        elif entry['gate'] in policy['release_fuzz']:
            times = [int(value) for value in re.findall(r'fuzz: elapsed: (\d+)s', log)]
            require(times and max(times) >= 60 and re.search(r'fuzz:.*execs:\s*[1-9]\d*', log) and
                    re.search(r'^PASS$', log, re.M) and 'FAIL' not in log, 'extended release fuzz gate absent/truncated/failed')
        elif entry['gate'] in ('format', 'vet'):
            require(not log.strip(), 'format/vet reported diagnostics')
    require(row.get('suite_binary_sha256') == identity['binaries']['ublk-suite'], 'release suite build binary differs')
    version = re.fullmatch(r'go version go(\d+)\.(\d+)\.\d+ linux/' + identity['architecture'],
                          snapshot.read(row['go_file']).strip())
    require(version and tuple(map(int, version.groups())) >= (1,25), 'release native Go metadata absent/below minimum')
    return gate(PASS, 'All nine release-check steps, mandatory unit/race rows, extended fuzz and exact suite binary checked')


def broad_matrix_rows(policy):
    source = git_blob(policy['candidate_commit'], 'docs/FEATURES.md').decode()
    line = next(line for line in source.splitlines() if line.startswith('| **B (47)** |'))
    names = re.findall(r'`([^`]+)`', line)
    require(len(names) == 47 and len(names) == len(set(names)), 'retained broad matrix scope changed')
    return names


def qualification_matrix(snapshot, row, identity, policy):
    matrix = snapshot.json(row['matrix_file'])
    require(matrix.get('go_ublk_commit') == identity['candidate'], 'historical matrix does not qualify fresh candidate')
    rows = matrix['runs']
    require(len({run['id'] for run in rows}) == len(rows), 'duplicate matrix row')
    by_id = {run['id']: run for run in rows}
    required = broad_matrix_rows(policy)
    require(set(required) <= set(by_id), 'required broad matrix row missing')
    references = row['run_evidence']
    require(set(references) == set(required), 'broad matrix raw receipt references incomplete')
    inventory = suite_registry(policy)
    from check_closeout import suite_gate
    checked_rows = {}
    for name in required:
        run = by_id[name]
        require(run.get('status') == 'pass' and run.get('ublk_drv') is True and run.get('oops') is False and
                run.get('arch') == 'x86_64', f'fresh required matrix row not passing: {name}')
        reference = references[name]
        binding(reference['binding'], identity)
        directory = snapshot.path(reference['directory'])
        sub = Snapshot(directory)
        require(not sub.errors, '; '.join(sub.errors))
        require(sub.read('suite-list.log').splitlines() == inventory, f'partial/invented suite inventory: {name}')
        suite = suite_gate(directory)
        raw_rows = suite_rows(sub.read('suite.log'))
        raw_by_name = {result['test']: result for result in raw_rows}
        baseline = set(policy['selected_tests']) - set(policy['permitted_packet_skips']) - {
            'recovery/kill-and-recover', 'recovery/detach-handoff'}
        require(all(raw_by_name[test]['status'] == 'pass' for test in baseline),
                f'broad baseline integrity/cleanup skipped: {name}')
        aggregate_rows = run['results']
        require(len({result['test'] for result in aggregate_rows}) == len(aggregate_rows), 'duplicate matrix result cell')
        aggregate = {result['test']: result for result in aggregate_rows}
        require(all(aggregate.get(test, {}).get('status') == result['status'] for test, result in raw_by_name.items()),
                f'matrix summary disagrees with raw suite: {name}')
        require(not any(result['status'] in ('fail','error','timeout') for result in aggregate_rows),
                f'matrix row contains hidden failure: {name}')
        units = [result for result in aggregate_rows if result['test'].startswith('unit/')]
        require(units and all(result['status'] == 'pass' and
                re.match(r'[1-9]\d* pass, 0 fail,', result.get('detail', '')) for result in units),
                f'matrix unit summary absent/zero/skipped: {name}')
        before, after, delta = (sub.read('dmesg-' + n + '.txt') for n in ('before', 'after', 'delta'))
        require(after.startswith(before) and after[len(before):] == delta, f'matrix dmesg comparison incomplete: {name}')
        from closeout_common import diagnostics
        # Retain documented zero-copy kernel diagnostic classification in the
        # broad historical contract; the v03 narrow packet has no such waiver.
        slot = next((slot for slot in policy['kernels'] if re.search(r'(?<!\d)' + re.escape(slot) + r'(?!\d)', run['kernel'])), '')
        diagnostics_result = diagnostics(delta, slot)
        unexpected = [line for line in diagnostics_result['unexpected'] if not (
            re.search(r'UBSAN: array-index-out-of-bounds in \S*io_uring/rsrc\.c:\d+:\d+', line) and
            'io_buffer_register_bvec' in delta)]
        require(not unexpected, f'unexpected matrix kernel diagnostic: {name}')
        cleanup = sub.json('cleanup.json')
        require(cleanup.get('verified') is True and cleanup.get('registrations_after') == [] and
                cleanup.get('blocks_after') == [], f'baseline matrix cleanup failed: {name}')
        require(run.get('summary', {}).get('fail') == 0 and run.get('summary', {}).get('error') == 0,
                f'matrix aggregate disagrees with passing raw rows: {name}')
        sub.final()
        checked_rows[name] = dict(status=PASS, suite=suite)
    return gate(PASS, 'All retained 47 broad mainline/distro rows have fresh full-suite/dmesg/cleanup evidence', rows=checked_rows)


def qualification_assertions(snapshot, row, names, required_flags, require_writes=True):
    rows = suite_rows(snapshot.read(row['results_file']))
    require([result['test'] for result in rows] == names, 'targeted qualification rows missing, duplicate or reordered')
    for result in rows:
        require(result['status'] == 'pass' and result['duration_s'] > 0, 'targeted safety check failed or skipped')
        require(all(result.get(name) is True for name in required_flags), 'targeted safety assertion absent/failed')
        require(type(result.get('io_errors')) is int and result['io_errors'] == 0, 'targeted I/O error evidence absent/nonzero')
        if require_writes:
            require(type(result.get('verified_writes')) is int and result['verified_writes'] > 0,
                    'zero acknowledged write qualification')
        else:
            require(type(result.get('verified_control_outcomes')) is int and result['verified_control_outcomes'] > 0,
                    'zero verified injected control outcomes')
            if result['test'].endswith('pre-queue-control-failure'):
                require(result.get('backend_users_started') is False, 'pre-queue fault started backend users')
    return gate(PASS, 'Every targeted safety result and raw assertion checked', rows=len(rows))


def read_qualifications(directory, identity, policy):
    """Consume supplementary raw gates; never allow a checklist PASS envelope."""
    snapshot = Snapshot(directory)
    names = ['release_check', 'broad_kernel_matrix', 'native_arm64', 'shipped_systemd', 'constructor_kernel_fault_injection']
    cells = {name: gate(UNRUN, 'Same-candidate supplemental raw qualification not supplied') for name in names}
    try:
        if snapshot.errors == ['receipt directory absent']:
            raise FileNotFoundError('Supplemental raw qualifications not supplied')
        require(not snapshot.errors, '; '.join(snapshot.errors))
        manifest = snapshot.json('qualification.json')
        require(isinstance(manifest, dict), 'qualification manifest is not an object')
        require(manifest.get('schema') == 1, 'qualification schema differs')
        binding(manifest['binding'], identity)
        files = manifest['raw_sha256']
        require(isinstance(files, dict) and set(files) == set(snapshot.hashes) - {'qualification.json'},
                'supplemental raw file inventory incomplete/extra')
        for name, digest in files.items():
            snapshot.path(name)
            require(isinstance(digest, str) and HASH.fullmatch(digest) and snapshot.hashes[name] == digest,
                    f'supplemental raw hash differs: {name}')
        gates = manifest['gates']
        require(isinstance(gates, dict) and set(gates) <= set(names), 'unknown supplemental support gate')
        for name, row in gates.items():
            require(isinstance(row, dict), 'qualification gate is not an object')
            if name == 'release_check':
                cells[name] = checked(qualification_release_check, snapshot, row, identity, policy)
            elif name == 'broad_kernel_matrix':
                cells[name] = checked(qualification_matrix, snapshot, row, identity, policy)
            elif name == 'native_arm64':
                try:
                    arm = row['identity']
                    for key in ('candidate', 'git_tree', 'source_sha256', 'files', 'policy_sha256'):
                        require(arm.get(key) == identity.get(key), 'arm64 source differs')
                    require(arm.get('architecture') == 'arm64' and set(arm.get('binaries', {})) >= {'ublk-loop','ublk-suite'} and
                            all(HASH.fullmatch(value) for value in arm['binaries'].values()), 'arm64 exact executable identities absent')
                    packet = read_packet(snapshot.path(row['directory']), arm, row['kernel_slot'], policy)
                    cells[name] = gate(packet['status'], 'Fresh native arm64 packet; cross-build cannot substitute', packet=packet)
                except (ValueError, KeyError, TypeError, OSError) as error:
                    cells[name] = gate(FAIL, str(error))
            elif name == 'shipped_systemd':
                expected_units = {path: identity['files'][path] for path in
                                  ('examples/systemd/srv-ublk0.mount','examples/systemd/ublk-loop@.service')}
                if row.get('unit_files') != expected_units:
                    cells[name] = gate(FAIL, 'shipped systemd unit identity differs')
                else:
                    cells[name] = checked(qualification_assertions, snapshot, row,
                        ['mounted/writer','mounted/crash','mounted/upgrade','mounted/shutdown-reboot'],
                        ['acknowledged_bytes_match','cleanup_verified','shipped_units_used'])
            else:
                cells[name] = checked(qualification_assertions, snapshot, row,
                    ['constructor/late-START','constructor/late-END_RECOVERY','constructor/held-handler-cleanup','constructor/pre-queue-control-failure'],
                    ['fault_injected','cleanup_verified','storage_retained_until_cleanup','final_control_outcome_reconciled'], False)
    except FileNotFoundError as error:
        cells['admission'] = gate(UNRUN, str(error))
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError, AttributeError) as error:
        cells['admission'] = gate(FAIL, str(error))
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'Supplemental inputs unchanged'))[1])
    fixture_only = any(name.endswith('FIXTURE-ONLY.txt') for name in snapshot.hashes)
    return dict(status=combine(cells.values()), cells=cells, fixture_only=fixture_only,
                original_evidence=snapshot.audit())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    for name in ('fixture', 'eligibility', 'history'):
        item = sub.add_parser(name)
        item.add_argument('--out', type=Path, required=True)
    item = sub.add_parser('evaluate')
    item.add_argument('--identity', type=Path)
    item.add_argument('--receipts', type=Path, required=True)
    item.add_argument('--closeout-manifest', type=Path)
    item.add_argument('--performance', type=Path)
    item.add_argument('--archive', type=Path)
    item.add_argument('--qualifications', type=Path)
    item.add_argument('--out', type=Path, required=True)
    item = sub.add_parser('archive')
    item.add_argument('--root', type=Path, required=True)
    item.add_argument('--identity', type=Path)
    item.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    policy = policy_input()
    expected = eligibility(policy)
    events = loads((ROOT / 'tests/fixtures/wave8-release/events.json').read_text())
    mechanics = release_mechanics(policy, events)
    for name in ('receipts', 'performance', 'root', 'archive', 'qualifications'):
        original = getattr(args, name, None)
        if original:
            require(not args.out.resolve().is_relative_to(original.resolve()), 'output would mutate supplied input directory')
    if getattr(args, 'closeout_manifest', None):
        require(not args.out.resolve().is_relative_to(args.closeout_manifest.parent.resolve()),
                'output would mutate supplied manifest bundle')
    out = safe_out(args.out)
    if args.command == 'history':
        result = historical_replay(policy)
        write_json(out / 'historical-arithmetic.json', result)
        print(json.dumps(dict(status=result['status'], new_performance_claim=False, out=str(out))))
        return 0
    if args.command == 'eligibility':
        write_json(out / 'identity.json', expected)
        write_json(out / 'policy.json', policy)
        (out / 'coordinator-commands.md').write_text(coordinator_commands(policy))
        print(json.dumps(dict(status=UNRUN, candidate=expected['candidate'], out=str(out), binaries='not supplied')))
        return 0
    if args.command == 'fixture':
        result = fixture_command(out, policy, expected, mechanics)
        print(json.dumps(dict(status=PASS, consumer_fixtures_only=True, product_outcome=result['outcome'], out=str(out))))
        return 0
    identity = loads(args.identity.read_text()) if args.identity else expected
    if args.command == 'archive':
        result = validate_archive(args.root, identity, policy)
        identity_status = checked(identity_gate, identity, expected)
        result['expected_identity'] = identity_status
        result['status'] = combine([result, identity_status])
        write_json(out / 'archive-verdict.json', result)
        print(json.dumps(dict(status=result['status'], correctness_claim=False, out=str(out))))
        return 0 if result['status'] == PASS else 1
    packets = load_packets(args.receipts, identity, policy, args.closeout_manifest)
    performance = None
    if args.performance:
        require(args.closeout_manifest, '--performance requires --closeout-manifest')
        performance = read_performance(args.performance, args.closeout_manifest, identity)
    archives = [validate_archive(args.archive, identity, policy)] if args.archive else []
    qualifications = read_qualifications(args.qualifications, identity, policy) if args.qualifications else None
    result = decision(policy, identity, expected, packets, mechanics, performance, archives, qualifications)
    result['historical_arithmetic'] = historical_replay(policy)
    write_decision(out, result, policy)
    print(json.dumps(dict(outcome=result['outcome'], release_policy=result['release_policy']['status'], out=str(out))))
    return 0 if result['outcome'] == 'eligible-for-Bryan-decision' else 1


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (ValueError, OSError, KeyError, TypeError, IndexError) as error:
        print('wave8-release-evidence: FAIL: ' + str(error), file=sys.stderr)
        sys.exit(2)
