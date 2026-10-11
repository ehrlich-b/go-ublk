#!/usr/bin/env python3
"""Offline, read-only v0.3 evidence consumer. Never executes a supplied command.

Policy and candidate are immutable inputs. PASS describes a checked cell, never
an absent test or a synthetic fixture. Output directories must be new and private.
See tests/fixtures/wave8-release/README.md for formats and coordinator commands.
"""
import argparse
from collections import Counter
from decimal import Decimal
import hashlib
import json
import math
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
POLICY_FILE = ROOT / 'tests/fixtures/wave8-release/policy.json'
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


def git_blob(pin, path):
    return subprocess.check_output(['git', '-C', str(ROOT), 'show', f'{pin}:{path}'])


def policy_input():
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
    return policy


def eligibility(policy):
    """Extract the pinned source inventory without reading another clone's worktree."""
    pin = policy['candidate_commit']
    names = subprocess.check_output(['git', '-C', str(ROOT), 'ls-tree', '-r', '--name-only',
                                     '-z', pin]).decode().rstrip('\0').split('\0')
    files = {name: sha(git_blob(pin, name)) for name in names}
    return dict(schema=1, candidate=pin, git_tree=policy['candidate_git_tree'],
                source_sha256=object_hash(files), files=files, architecture=policy['architecture'],
                minimum_go=policy['minimum_go'], binaries={},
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
        for path in sorted(directory.iterdir()):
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
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError) as error:
        return gate(FAIL, str(error))


def identity_gate(identity, expected):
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
    for key in ('candidate', 'git_tree', 'source_sha256', 'architecture', 'binaries', 'policy_sha256'):
        require(row.get(key) == identity.get(key), f'mixed candidate binding: {key}')
    require(identity.get('binaries'), 'candidate binary identity absent')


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
             'dmesg_cleanup': checked(packet_dmesg, snapshot)}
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
    return dict(format='v03-kernel-packet', status=combine(cells.values()), cells=cells,
                fixture_only='FIXTURE-ONLY.txt' in snapshot.hashes, original_evidence=snapshot.audit())


def support_scope(packets, policy):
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
    return dict(status=combine(scopes.values()), claims=scopes,
                default_dispatch=policy['default_dispatch'], inline_default=policy['inline_default'],
                experimental='RequestHandle, RequestHandlerFunc, WriteZeroesNoUnmapBackend, NonBlockingDeclarer, pool/auto/adaptive and advanced modes',
                policy_choice='Bryan must decide any supported-use restriction; none is silently selected')
