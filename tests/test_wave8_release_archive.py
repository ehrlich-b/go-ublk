"""Supplied-data archive and independent historical arithmetic witnesses."""
import copy
from fractions import Fraction
import json
from pathlib import Path
import tempfile
import unittest

from test_wave8_release_evidence import w, materialize, ROOT


class ArchiveTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.expected = w.eligibility(cls.policy)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(dir=ROOT / '.scratch/tmp')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / 'supplied'
        self.root.mkdir()
        self.identity = dict(self.expected, binaries={'ublk-loop':w.sha(b'FIXTURE loop'), 'ublk-suite':w.sha(b'FIXTURE suite')})
        for slot in self.policy['kernels']:
            materialize(self.root / slot, self.identity, slot)
        self.manifest = w.fixture_archive(self.root, self.identity, self.policy)

    def read(self):
        return w.validate_archive(self.root, self.identity, self.policy)

    def update_manifest(self):
        (self.root / 'archive.json').write_text(json.dumps(self.manifest))

    def test_complete_archive_checks_every_reference_but_not_correctness(self):
        result = self.read()
        self.assertEqual(result['status'], w.PASS, result)
        self.assertEqual(result['cells']['files']['referenced_files'], len(self.manifest['files']))
        self.assertFalse(result['correctness_claim'])

    def test_missing_kernel_and_referenced_file_rejected(self):
        (self.root / '6.8/commit.txt').unlink()
        result = self.read()
        self.assertEqual(result['status'], w.FAIL)
        self.assertEqual(result['cells']['kernels']['cells']['6.8']['status'], w.UNRUN)
        self.assertIn('6.8/commit.txt', result['cells']['files']['reason'])
        self.assertIn('7.3-rc3/commit.txt', result['original_evidence']['sha256'])

    def test_missing_kernel_mapping_rejected(self):
        del self.manifest['kernels']['6.8']
        self.update_manifest()
        self.assertEqual(self.read()['status'], w.FAIL)

    def test_duplicate_kernel_paths_rejected(self):
        self.manifest['kernels']['7.0'] = '6.8'
        self.update_manifest()
        self.assertEqual(self.read()['status'], w.FAIL)

    def test_stale_binary_receipt_is_not_admitted(self):
        changed = dict(self.identity, binaries=dict(self.identity['binaries'], **{'ublk-loop':w.sha(b'FIXTURE looQ')}))
        result = w.validate_archive(self.root, changed, self.policy)
        self.assertEqual(result['status'], w.FAIL)
        self.assertEqual(result['cells']['candidate']['status'], w.FAIL)
        self.assertEqual(result['cells']['kernels']['cells']['6.12']['status'], w.FAIL)

    def test_changed_file_does_not_erase_original_observed_hashes(self):
        path = self.root / '7.0/unit.log'
        path.write_text(path.read_text() + 'changed\n')
        observed = w.Snapshot(self.root).hashes
        result = self.read()
        self.assertEqual(result['status'], w.FAIL)
        self.assertEqual(result['original_evidence']['sha256'], observed)
        self.assertEqual(w.Snapshot(self.root).hashes, observed)

    def test_malformed_manifest_keeps_all_input_hashes(self):
        (self.root / 'archive.json').write_text('invalid JSON')
        observed = w.Snapshot(self.root).hashes
        result = self.read()
        self.assertEqual(result['status'], w.FAIL)
        self.assertEqual(result['original_evidence']['sha256'], observed)
        self.assertEqual(w.Snapshot(self.root).hashes, observed)

    def test_duplicate_manifest_keys_rejected(self):
        (self.root / 'archive.json').write_text('{"schema":1,"schema":1}')
        self.assertEqual(self.read()['status'], w.FAIL)

    def test_unreferenced_and_bad_digest_files_rejected(self):
        (self.root / 'unexpected.txt').write_text('unreferenced')
        self.assertEqual(self.read()['status'], w.FAIL)
        (self.root / 'unexpected.txt').unlink()
        name = next(iter(self.manifest['files']))
        self.manifest['files'][name] = 'bad digest'
        self.update_manifest()
        self.assertEqual(self.read()['status'], w.FAIL)

    def test_absolute_parent_and_noncanonical_paths_rejected(self):
        original = copy.deepcopy(self.manifest)
        for name in ('/etc/passwd','../outside','6.8/../6.12/commit.txt','6.8//commit.txt','6.8/./commit.txt','6.8\\commit.txt'):
            self.manifest = copy.deepcopy(original)
            self.manifest['files'][name] = '0'*64
            self.update_manifest()
            with self.subTest(name=name):
                self.assertEqual(self.read()['status'], w.FAIL)

    def test_leaf_and_parent_symlinks_never_read_targets(self):
        outside = self.root.parent / 'private.txt'
        outside.write_text('PRIVATE must not be read')
        (self.root / 'leaf').symlink_to(outside)
        result = self.read()
        self.assertEqual(result['status'], w.FAIL)
        self.assertNotIn('leaf', result['original_evidence']['sha256'])
        self.assertNotIn(w.sha(outside.read_bytes()), result['original_evidence']['sha256'].values())
        (self.root / 'leaf').unlink()
        (self.root / 'directory').symlink_to(outside.parent, target_is_directory=True)
        self.assertEqual(self.read()['status'], w.FAIL)

    def test_root_symlink_and_absent_archive(self):
        alias = self.root.parent / 'alias'
        alias.symlink_to(self.root, target_is_directory=True)
        self.assertEqual(w.validate_archive(alias, self.identity, self.policy)['status'], w.FAIL)
        self.assertEqual(w.validate_archive(self.root.parent / 'missing', self.identity, self.policy)['status'], w.UNRUN)

    def test_snapshot_detects_between_read_mutation(self):
        snapshot = w.Snapshot(self.root)
        path = self.root / '6.12/go.txt'
        path.write_text('different')
        with self.assertRaises(ValueError):
            snapshot.read('6.12/go.txt')
        with self.assertRaises(ValueError):
            snapshot.final()

    def test_deadline_and_runner_provenance_required(self):
        path = self.root / '6.12/packet-provenance.json'
        original = json.loads(path.read_text())
        for key, value in [('elapsed_seconds',1621),('source_clean',False),('native',False),('runner_sha256','0'*64),('returncode',1)]:
            altered = dict(original, **{key:value})
            path.write_text(json.dumps(altered))
            packet = w.read_packet(path.parent, self.identity, '6.12', self.policy)
            self.assertEqual(packet['cells']['launcher_budget']['status'], w.FAIL)
        path.unlink()
        packet = w.read_packet(path.parent, self.identity, '6.12', self.policy)
        self.assertEqual(packet['cells']['launcher_budget']['status'], w.UNRUN)
        self.assertEqual(packet['cells']['suite']['status'], w.PASS)

    def test_output_directory_cannot_overwrite_prior_receipt(self):
        out = self.root.parent / 'output'
        w.safe_out(out)
        (out / 'prior.txt').write_text('immutable')
        with self.assertRaises(ValueError):
            w.safe_out(out)
        self.assertEqual((out / 'prior.txt').read_text(), 'immutable')


class ArithmeticTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.result = w.historical_replay(cls.policy)

    def test_exact_published_comparison_matches_fraction_oracle(self):
        row = self.result['null_4k_comparison']
        exact = Fraction('750904.23') / Fraction('751428.28')
        self.assertLess(abs(Fraction(row['ratio']) - exact), Fraction(1,10**26))
        self.assertEqual(row['delta_iops'], '-524.05')
        self.assertFalse(row['meets_reference_bound'])
        self.assertEqual(self.result['strict_reference_bound']['status'], w.FAIL)

    def test_integer_750904_vs_751428_is_also_strictly_below_reference(self):
        row = self.result['integer_750904_vs_751428']
        self.assertEqual(row['delta_iops'], '-524')
        self.assertFalse(row['meets_reference_bound'])
        exact_deficit = Fraction(524 * 100, 751428)
        self.assertLess(abs(Fraction(row['deficit_percent']) - exact_deficit), Fraction(1,10**24))

    def test_rounded_parity_rejected_and_equality_is_only_bound_not_superiority(self):
        for go, rust in [('750904','751428'),('750904.23','751428.28'),('99.999999','100')]:
            with self.assertRaises(ValueError):
                w.reject_rounded_parity(go, rust, True)
        equal = w.reject_rounded_parity('100','100',True)
        self.assertTrue(equal['meets_reference_bound'])
        self.assertEqual(equal['delta_iops'], '0')

    def test_historical_ram_regressions_preserve_default_and_are_not_fresh_measurements(self):
        rows = self.result['ram_regressions']
        for workload, lower, upper in [('128k-read',14,15),('128k-write',23,24)]:
            row = rows[workload]
            exact = (Fraction(row['goroutine_iops']) - Fraction(row['inline_iops'])) / Fraction(row['goroutine_iops']) * 100
            observed = Fraction(row['loss_percent'])
            self.assertLess(abs(exact-observed), Fraction(1,10**24))
            self.assertGreater(observed, lower)
            self.assertLess(observed, upper)
            self.assertFalse(row['default_change_supported'])
        self.assertFalse(self.result['quiet_window_confirmed'])
        self.assertFalse(self.result['new_performance_claim'])
        self.assertEqual(self.result['current_candidate_parity']['status'], w.UNRUN)
        self.assertEqual(self.result['default_dispatch'], 'goroutine')

    def test_invalid_benchmark_values_rejected(self):
        for go, rust in [('0','1'),('-1','1'),('NaN','1'),('1','Infinity')]:
            with self.assertRaises(ValueError):
                w.reject_rounded_parity(go, rust, True)

    def test_every_mandatory_cell_resolves_to_committed_code(self):
        result = w.required_cell_trace(self.policy)
        self.assertEqual(len(result), 40)
        altered = dict(self.policy, selected_tests=['io/invented'])
        with self.assertRaises(ValueError):
            w.required_cell_trace(altered)


if __name__ == '__main__':
    unittest.main()
