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


def read_closeout(directory, manifest_path, identity, slot, policy):
    """Consume the old format with its frozen checker, never its guest runner.

    The old closeout has no mounted loop/systemd evidence. Keep that gate missing
    even when its unfiltered kernel suite and cleanup checks are valid.
    """
    snapshot = Snapshot(directory)
    cells = {}
    try:
        require(not snapshot.errors, '; '.join(snapshot.errors))
        manifest_path = Path(manifest_path)
        bundle = Snapshot(manifest_path.parent)
        require(not bundle.errors, '; '.join(bundle.errors))
        manifest = loads(bundle.read(manifest_path.name))
        require(manifest['candidate']['commit'] == identity['candidate'], 'closeout candidate differs')
        require(manifest['candidate']['files'] == identity['files'], 'closeout source differs')
        require(manifest['candidate']['tree_sha256'] == identity['source_sha256'], 'closeout source fingerprint differs')
        require(identity['binaries'] and manifest['binaries'] == identity['binaries'], 'closeout executable identities differ')
        # These are existing immutable local parsers, not code from the archive.
        from closeout_common import validate_manifest
        from check_closeout import check_kernel
        validate_manifest(manifest, manifest_path.parent)
        digest = bundle.hashes[manifest_path.name]
        require(bundle.read('manifest.sha256').split()[0] == digest, 'manifest digest differs')
        original = check_kernel(snapshot.root, slot, manifest, digest)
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
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError) as error:
        cells['closeout'] = gate(FAIL, str(error))
    cells['input_preservation'] = checked(lambda: (snapshot.final(), gate(PASS, 'Inputs unchanged'))[1])
    return dict(format='dispatch-closeout', status=combine(cells.values()), cells=cells,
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
    from closeout_common import POLICY, schedule
    from check_closeout import binding as old_binding
    old_binding(performance, manifest, digest)
    require(performance.get('status') == 'COMPLETE' and performance.get('policy') == POLICY and
            performance.get('schedule') == schedule(), 'partial or changed performance window/schedule')
    require(performance.get('tree_sha256') == manifest['candidate']['tree_sha256'], 'performance source differs')
    require(performance.get('cpu_cleanup_verified') is True, 'CPU cleanup not verified')
    attestation = performance['attestation']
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
    jobs = data['jobs']
    require(len(jobs) == workload['numjobs'], 'fio worker count differs')
    histogram, iops, ios = Counter(), 0.0, 0
    for job in jobs:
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
        require(not snapshot.errors, '; '.join(snapshot.errors))
        bundle = Snapshot(Path(manifest_path).parent)
        require(not bundle.errors, '; '.join(bundle.errors))
        manifest = loads(bundle.read(Path(manifest_path).name))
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
        bundle.final()
    except FileNotFoundError as error:
        cells['performance_input'] = gate(UNRUN, str(error))
    except (ValueError, KeyError, TypeError, OSError, UnicodeError, IndexError, ImportError) as error:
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


def decision(policy, identity, expected, packets, mechanics, performance=None, archives=None):
    identity_result = checked(identity_gate, identity, expected)
    scope = support_scope(packets, policy)
    correctness = gate(combine([gate(row['status'], slot) for slot, row in packets.items()]),
                       'Fresh candidate correctness; six named kernel cells; never inherited historical matrix', kernels=packets)
    if set(packets) != set(policy['kernels']):
        correctness['status'] = FAIL
        correctness['reason'] = 'Missing or unexpected named kernel slots in decision inventory'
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
    fixture_only = any(row.get('fixture_only') for row in packets.values())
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
    lines = [result['outcome'] + ' — pinned v0.3 evidence decision', '',
             'Candidate: ' + result['candidate']['candidate'],
             'Git tree: ' + result['candidate']['git_tree'],
             'Source inventory SHA256: ' + result['candidate']['source_sha256'],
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


def materialize_fixture(directory, identity, slot):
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
    for name, text in contents.items():
        (directory / name).write_text(text)


def fixture_command(out, policy, expected, mechanics):
    identity = dict(expected, binaries={'ublk-loop': sha(b'FIXTURE loop'), 'ublk-suite': sha(b'FIXTURE suite')})
    packets = {}
    for slot in policy['kernels']:
        path = out / 'fixture-only' / slot
        materialize_fixture(path, identity, slot)
        packets[slot] = read_packet(path, identity, slot, policy)
        require(packets[slot]['status'] == PASS, f'complete parser fixture failed: {slot}')
    different = dict(identity, binaries=dict(identity['binaries'], **{'ublk-loop': sha(b'FIXTURE looQ')}))
    stale = read_packet(out / 'fixture-only/6.12', different, '6.12', policy)
    require(stale['cells']['metadata']['status'] == FAIL, 'one-byte different binary must invalidate inherited receipt')
    empty = load_packets(out / 'actual-receipts-not-supplied', expected, policy)
    actual = decision(policy, expected, expected, empty, mechanics)
    synthetic = decision(policy, identity, expected, packets, mechanics)
    require(synthetic['outcome'] == 'HOLD' and synthetic['fixture_only'], 'fixture contaminated release eligibility')
    write_json(out / 'fixture-verdicts.json', dict(status=PASS, scope='consumer fixtures only',
        complete_packets=6, mandatory_suite_rows=156, unit_model_rows=84, race_model_rows=84,
        same_candidate='parser accepts complete fixture', different_one_byte_candidate=stale,
        synthetic_decision=synthetic, product_acceptance=UNRUN))
    write_decision(out, actual, policy)
    return actual


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    for name in ('fixture', 'eligibility'):
        item = sub.add_parser(name)
        item.add_argument('--out', type=Path, required=True)
    item = sub.add_parser('evaluate')
    item.add_argument('--identity', type=Path)
    item.add_argument('--receipts', type=Path, required=True)
    item.add_argument('--closeout-manifest', type=Path)
    item.add_argument('--performance', type=Path)
    item.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    policy = policy_input()
    expected = eligibility(policy)
    events = loads((ROOT / 'tests/fixtures/wave8-release/events.json').read_text())
    mechanics = release_mechanics(policy, events)
    out = safe_out(args.out)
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
    packets = load_packets(args.receipts, identity, policy, args.closeout_manifest)
    performance = None
    if args.performance:
        require(args.closeout_manifest, '--performance requires --closeout-manifest')
        performance = read_performance(args.performance, args.closeout_manifest, identity)
    result = decision(policy, identity, expected, packets, mechanics, performance)
    write_decision(out, result, policy)
    print(json.dumps(dict(outcome=result['outcome'], release_policy=result['release_policy']['status'], out=str(out))))
    return 0 if result['outcome'] == 'eligible-for-Bryan-decision' else 1


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (ValueError, OSError, KeyError, TypeError, IndexError) as error:
        print('wave8-release-evidence: FAIL: ' + str(error), file=sys.stderr)
        sys.exit(2)
