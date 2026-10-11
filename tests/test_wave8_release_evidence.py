"""Independent hand-built receipts and mutation witnesses; no Go/devices/network."""
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'scripts'))
spec = importlib.util.spec_from_file_location('wave8_release', ROOT / 'scripts/wave8-release-evidence.py')
w = importlib.util.module_from_spec(spec)
spec.loader.exec_module(w)
FIXTURES = ROOT / 'tests/fixtures/wave8-release'


def materialize(directory, identity, slot='6.12'):
    fixture = json.loads((FIXTURES / 'packet.json').read_text())
    directory.mkdir(parents=True)
    def put(name, text):
        (directory / name).write_text(text)
    put('FIXTURE-ONLY.txt', 'Synthetic consumer test, never acceptance.\n')
    put('commit.txt', identity['candidate'] + '\n')
    kernel = fixture['kernel'].replace('6.12.111+deb13-cloud-amd64', slot)
    put('kernel.txt', kernel)
    put('go.txt', fixture['go'])
    put('io-uring-disabled.txt', '0\n')
    put('binaries.sha256', ''.join(f'{value}  bin/{key}\n' for key, value in identity['binaries'].items()))
    put('suite-list.txt', '\n'.join(fixture['suite']) + '\n')
    put('suite.jsonl', ''.join(json.dumps(dict(test=name, status='pass', duration_s=.01)) + '\n'
                            for name in fixture['suite']))
    log = ''.join(f'--- PASS: {name} (0.01s)\n' for name in fixture['model_passes']) + 'PASS\nok fixture 0.20s\n'
    put('unit.log', log)
    put('race.log', log)
    for target in fixture['fuzz_targets']:
        put(target + '.log', fixture['fuzz_log'])
    put('packet.log', fixture['packet_log'])
    put('dmesg-before.txt', fixture['dmesg_before'])
    put('dmesg-new.txt', fixture['dmesg_new'])
    put('dmesg-after.txt', fixture['dmesg_before'] + fixture['dmesg_new'])
    put('remaining-char.txt', '')
    put('remaining-block.txt', '')
    put('zero-copy-qualified.txt', 'yes')
    for i, resource in enumerate(fixture['loop_resources']):
        put(f'loop-{i}-resources.json', json.dumps(resource))
        put(f'loop-{i}.log', 'FIXTURE-ONLY: Press Ctrl+C\n')
    policy = json.loads((FIXTURES / 'policy.json').read_text())
    provenance = {key: identity[key] for key in
                  ('candidate', 'git_tree', 'source_sha256', 'architecture', 'binaries', 'policy_sha256')}
    provenance.update(schema=1, status='COMPLETE', returncode=0, elapsed_seconds=270,
                      deadline_seconds=1620, disposable=True, source_clean=True, native=True,
                      runner_sha256=policy['trace']['kernel_runner']['sha256'],
                      loop_runner_sha256=policy['trace']['loop_runner']['sha256'])
    put('packet-provenance.json', json.dumps(provenance))
    return directory


class EvidenceTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.expected = w.eligibility(cls.policy)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(dir=ROOT / '.scratch/tmp')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.identity = dict(self.expected, binaries={'ublk-loop': w.sha(b'FIXTURE loop'),
                                                      'ublk-suite': w.sha(b'FIXTURE suite')})
        self.packet = materialize(self.root / 'packet', self.identity)

    def read(self):
        return w.read_packet(self.packet, self.identity, '6.12', self.policy)

    def write(self, name, text):
        (self.packet / name).write_text(text)

    def test_every_scope_has_pinned_policy_trace(self):
        self.assertEqual(len(self.policy['kernels']), 6)
        self.assertEqual(len(self.policy['selected_tests']), 26)
        self.assertEqual(w.identity_gate(self.identity, self.expected)['status'], w.PASS)

    def test_binary_identity_absence_is_required_unrun(self):
        self.assertEqual(w.identity_gate(self.expected, self.expected)['status'], w.UNRUN)

    def test_source_and_tree_change_invalidate_inheritance(self):
        for field in ('candidate', 'git_tree', 'source_sha256', 'files', 'architecture', 'policy_sha256'):
            changed = dict(self.identity, **{field: 'different'})
            with self.subTest(field=field), self.assertRaises(ValueError):
                w.identity_gate(changed, self.expected)

    def test_handbuilt_complete_packet_is_parser_pass_only(self):
        result = self.read()
        self.assertEqual(result['status'], w.PASS, result)
        self.assertTrue(result['fixture_only'])
        self.assertEqual(result['cells']['suite']['counts'], {'pass': 26})
        self.assertEqual(result['cells']['models']['unit_pass_rows'], 14)

    def test_missing_packet_is_required_unrun(self):
        result = w.read_packet(self.root / 'absent', self.identity, '6.12', self.policy)
        self.assertEqual(result['status'], w.UNRUN)

    def test_process_exit_zero_cannot_replace_suite(self):
        self.write('suite.jsonl', '')
        self.assertEqual(self.read()['cells']['suite']['status'], w.FAIL)

    def test_missing_and_duplicate_suite_rows_fail(self):
        lines = (self.packet / 'suite.jsonl').read_text().splitlines()
        for mutated in (lines[:-1], lines + [lines[0]], list(reversed(lines))):
            self.write('suite.jsonl', '\n'.join(mutated) + '\n')
            self.assertEqual(self.read()['cells']['suite']['status'], w.FAIL)

    def test_zero_test_unit_log_is_not_pass(self):
        self.write('unit.log', 'PASS\nok fixture [no tests to run]\n')
        self.assertEqual(self.read()['cells']['models']['status'], w.FAIL)

    def test_missing_constructor_model_fails_even_with_go_pass(self):
        text = (self.packet / 'unit.log').read_text()
        self.write('unit.log', '\n'.join(text.splitlines()[1:]))
        self.assertEqual(self.read()['cells']['models']['status'], w.FAIL)

    def test_empty_fuzz_is_not_pass(self):
        self.write('FuzzRingLayout.log', 'PASS\n')
        self.assertEqual(self.read()['cells']['models']['status'], w.FAIL)

    def test_stale_binary_and_wrong_candidate_fail(self):
        self.write('binaries.sha256', '0' * 64 + '  bin/ublk-loop\n' +
                   self.identity['binaries']['ublk-suite'] + '  bin/ublk-suite\n')
        self.assertEqual(self.read()['cells']['metadata']['status'], w.FAIL)
        self.write('commit.txt', '0' * 40)
        self.assertEqual(self.read()['cells']['metadata']['status'], w.FAIL)

    def test_kernel_family_and_prerelease_matching(self):
        for release, expected in [('6.8.12-distro', '6.8'), ('7.3.0-rc3+test', '7.3-rc3'), ('7.2.9-custom', '7.2.9')]:
            self.assertEqual(w.kernel_slot(release, self.policy['kernels']), expected)
        for release in ('7.2.90', '6.80', '7.3-rc4', '7.3.0', '7.2.8'):
            with self.assertRaises(ValueError):
                w.kernel_slot(release, self.policy['kernels'])

    def test_wrong_kernel_architecture_or_toolchain_fails(self):
        for file, value in [('kernel.txt', 'Linux fixture 7.2.8 x86_64 GNU/Linux'),
                            ('kernel.txt', 'Linux fixture 6.12 aarch64 GNU/Linux'),
                            ('go.txt', 'go version go1.24.9 linux/amd64')]:
            with self.subTest(file=file, value=value):
                original = (self.packet / file).read_text()
                self.write(file, value)
                self.assertEqual(self.read()['cells']['metadata']['status'], w.FAIL)
                self.write(file, original)

    def test_feature_skip_narrows_only_documented_claim(self):
        rows = [json.loads(line) for line in (self.packet / 'suite.jsonl').read_text().splitlines()]
        for row in rows:
            if row['test'] == 'features/resize':
                row.update(status='skip', detail='kernel lacks RESIZE (reports 0, known=true)')
        self.write('suite.jsonl', ''.join(json.dumps(row) + '\n' for row in rows))
        packet = self.read()
        self.assertEqual(packet['status'], w.PASS)
        scope = w.support_scope({'6.12': packet}, self.policy)['claims']
        self.assertEqual(scope['default_copy']['status'], w.UNRUN)
        self.assertEqual(scope['default_copy']['kernels']['6.12']['status'], w.PASS)
        self.assertEqual(scope['quiesced_resize']['status'], w.UNRUN)
        self.assertEqual(scope['zero_copy']['kernels']['6.12']['status'], w.PASS)

    def test_baseline_recovery_skip_or_failure_holds(self):
        rows = [json.loads(line) for line in (self.packet / 'suite.jsonl').read_text().splitlines()]
        for status in ('skip', 'fail', 'timeout', 'error'):
            rows[-1].update(status=status, detail='kernel lacks driver')
            self.write('suite.jsonl', ''.join(json.dumps(row) + '\n' for row in rows))
            result = self.read()
            self.assertEqual(result['status'], w.FAIL)
            self.assertEqual(w.support_scope({'6.12': result}, self.policy)['claims']['default_copy']['status'], w.FAIL)

    def test_prerequisite_skip_is_not_feature_skip(self):
        rows = [json.loads(line) for line in (self.packet / 'suite.jsonl').read_text().splitlines()]
        rows[-3].update(status='skip', detail='missing root privileges')
        self.write('suite.jsonl', ''.join(json.dumps(row) + '\n' for row in rows))
        self.assertEqual(self.read()['cells']['suite']['status'], w.FAIL)

    def test_dmesg_wrap_warning_and_inconsistent_inventory_fail(self):
        for name, value in [('dmesg-after.txt', 'wrapped'), ('dmesg-new.txt', 'mismatch'),
                            ('remaining-block.txt', '/sys/class/block/ublkb0\n')]:
            original = (self.packet / name).read_text()
            self.write(name, value)
            self.assertEqual(self.read()['cells']['dmesg_cleanup']['status'], w.FAIL)
            self.write(name, original)
        self.write('dmesg-new.txt', 'WARNING: fixture\n')
        self.write('dmesg-after.txt', (self.packet / 'dmesg-before.txt').read_text() + 'WARNING: fixture\n')
        self.assertEqual(self.read()['cells']['dmesg_cleanup']['status'], w.FAIL)

    def test_loop_resource_and_allocation_failures_hold(self):
        self.write('loop-1-resources.json', '{"pid":1001,"fd_count":8,"map_count":13}')
        self.assertEqual(self.read()['cells']['loop']['status'], w.FAIL)
        self.write('packet.log', (self.packet / 'packet.log').read_text().replace('131072 -> 131072', '131072 -> 0'))
        self.assertEqual(self.read()['cells']['loop']['status'], w.FAIL)

    def test_zero_copy_marker_inconsistent_with_results_fails(self):
        self.write('zero-copy-qualified.txt', 'no')
        self.assertEqual(self.read()['cells']['zero_copy_marker']['status'], w.FAIL)

    def test_duplicate_json_keys_fail(self):
        self.write('loop-0-resources.json', '{"pid":1001,"pid":1002,"fd_count":8,"map_count":13}')
        self.assertEqual(self.read()['cells']['loop']['status'], w.FAIL)

    def test_hashes_survive_parse_failure_and_inputs_unchanged(self):
        before = w.Snapshot(self.packet).hashes
        self.write('loop-0-resources.json', 'broken JSON')
        altered = w.Snapshot(self.packet).hashes
        result = self.read()
        self.assertEqual(result['original_evidence']['sha256'], altered)
        self.assertEqual(w.Snapshot(self.packet).hashes, altered)
        self.assertNotEqual(before['loop-0-resources.json'], altered['loop-0-resources.json'])


if __name__ == '__main__':
    unittest.main()
