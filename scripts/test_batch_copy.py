"""Small functional fixtures, never performance evidence or live device I/O."""
import copy
import importlib.util
import json
from pathlib import Path
import unittest
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent.parent


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace('-', '_'), ROOT / 'scripts' / f'{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


plan = load('batch-copy-plan')
guest = load('batch-copy-guest')


class InventoryTests(unittest.TestCase):
    def test_cli_registrations_and_default_flags(self):
        manifest = json.loads(plan.MANIFEST.read_text())
        for name in ('mem', 'loop'):
            source = (ROOT / f'examples/ublk-{name}/main.go').read_text()
            for flag in manifest['cli_help']['required_flags']:
                self.assertIn(f'"{flag[1:]}"', source)
            self.assertIn('flag.Bool("measure-batch", false', source)
            self.assertIn('flag.String("measure-copy", "default"', source)
            self.assertIn('params.BatchIO = *measureBatch', source)
            self.assertIn('params.EnableUserCopy = userCopy', source)
        self.assertEqual(manifest['feature_bits']['BATCH_IO'], 32768)


class PlanTests(unittest.TestCase):
    def test_g4_geometry_counts_schedule_and_profile_separation(self):
        result = plan.generate(kernels=('7.1',), include_g7=False)
        self.assertEqual(len(result['cohorts']), 42)
        self.assertEqual({c['geometry']['queues'] for c in result['cohorts']}, {1, 2, 4})
        self.assertEqual({c['geometry']['depth'] for c in result['cohorts']}, {1, 32, 64, 128})
        for cohort in result['cohorts']:
            entries = cohort['schedule']
            self.assertEqual(len(entries), 13)
            self.assertTrue(all(e['phase'] == 'timed' for e in entries[:-2]))
            self.assertTrue(all(e['phase'] == 'profile' for e in entries[-2:]))
            self.assertEqual(cohort['variants']['B']['requires'], ['BATCH_IO'])
            for round_number in (1, 2, 3):
                row = [e for e in entries if e['round'] == round_number]
                self.assertEqual({e['variant'] for e in row}, {'A', 'B'})
                self.assertEqual(sum(e['kind'] == 'aa' for e in row), 1)
        self.assertIsNotNone(result['provenance']['tree_sha256'])

    def test_bad_rounds_and_kernels(self):
        for rounds in (0, 2, 11):
            with self.assertRaises(ValueError):
                plan.generate(rounds=rounds)
        with self.assertRaises(ValueError):
            plan.generate(kernels=('6.12',))

    def test_g7_blocks_mixtures_and_explicit_unsupported_context(self):
        result = plan.generate(kernels=('7.2',))
        rows = [c for c in result['cohorts'] if c['group'] == 'G7']
        self.assertEqual(len(rows), 432)
        self.assertEqual({c['geometry']['block_bytes'] for c in rows}, {131072, 262144})
        self.assertEqual({c['geometry']['read_percent'] for c in rows}, {0, 70, 100})
        for c in rows:
            b = c['variants']['B']
            if c['variants']['A']['backend'] == 'mem' and b['copy'] == 'zero':
                self.assertEqual(b['support'], 'unsupported')
            if b['backend'] == 'brd':
                self.assertEqual(b['support'], 'context')
                self.assertFalse(b['eligible_for_winner'])
        self.assertIn('logical', result['policy']['copy_bytes']['transport_copy_bytes'])


class GuestTests(unittest.TestCase):
    def test_plan_rejects_altered_queue_and_schedule(self):
        data = plan.generate(kernels=('7.1',), include_g7=False)
        with tempfile.TemporaryDirectory(dir=ROOT / '.scratch') as directory:
            path = Path(directory) / 'plan.json'
            path.write_text(json.dumps(data))
            self.assertEqual(len(guest.read_plan(path)['cohorts']), 42)
            for change in ('queues', 'schedule', 'mode'):
                altered = copy.deepcopy(data)
                c = altered['cohorts'][0]
                if change == 'queues':
                    c['geometry']['queues'] = 8
                elif change == 'schedule':
                    c['schedule'][2]['variant'] = 'B'
                else:
                    c['variants']['B']['protocol'] = 'per-tag'
                path.write_text(json.dumps(altered))
                with self.assertRaises(ValueError):
                    guest.read_plan(path)

    def test_marker_refuses_root_or_hostname_assumptions(self):
        data = plan.generate(kernels=('7.1',), include_g7=False)
        p = data['provenance']
        p['binaries'] = {'ublk-mem': {'sha256': 'a'*64}, 'ublk-loop': {'sha256': 'b'*64}}
        data['dependency']['final_wave3_dispatch_head'] = 'c'*40
        marker = {'schema': 1, 'disposable_ublk_guest': True, 'production': False,
                  'hostname': 'literal-guest', 'kernel_release': '7.1.9-test', 'guest_id': 'throwaway-102',
                  'source_head': p['head'], 'tree_sha256': p['tree_sha256'],
                  'binary_sha256': {k: v['sha256'] for k, v in p['binaries'].items()},
                  'dispatch_head': 'c'*40, 'quiet_window': {'confirmed': True, 'physical_core_note': 'fixture'}}
        guest.marker_check(marker, data, hostname='literal-guest', kernel='7.1.9-test', guest_kind='kvm')
        for key, bad in [('production', True), ('disposable_ublk_guest', False), ('hostname', 'prod'),
                         ('source_head', 'f'*40), ('tree_sha256', 'f'*64), ('binary_sha256', {})]:
            altered = dict(marker, **{key: bad})
            with self.subTest(key=key), self.assertRaises(ValueError):
                guest.marker_check(altered, data, hostname='literal-guest', kernel='7.1.9-test', guest_kind='kvm')
        with self.assertRaises(ValueError):
            guest.marker_check(marker, data, hostname='literal-guest', kernel='7.1.9-test', guest_kind='none')

    def test_existing_cleanup_reused_and_script_syntax(self):
        original = (ROOT / 'scripts/perf-profile.sh').read_text()
        function = original[original.index('stop_server() {'):original.index('\ncleanup() {')]
        self.assertEqual(guest.cleanup_function(), function)
        syntax = subprocess.run(['bash', '-n'], input=guest.lifecycle_script(), text=True, capture_output=True)
        self.assertEqual(syntax.returncode, 0, syntax.stderr)
        self.assertIn('--signal-owned', guest.lifecycle_script())
        self.assertIn('pidfd_send_signal', (ROOT / 'scripts/batch-copy-guest.py').read_text())

    def test_fio_command_bounds_and_separate_correctness(self):
        g = plan.make_cohort('G7', '7.1', 'loop', 2, 64, 131072, 'randrw', 8, 'user')['geometry']
        command = guest.fio_command('/dev/ublkb7', g, 'result.json')
        self.assertIn('--number_ios=131072', command)
        self.assertIn('--time_based=0', command)
        self.assertIn('--allow_file_create=0', command)
        self.assertIn('--rwmixread=70', command)
        self.assertFalse(any(a.startswith('--verify=') for a in command))
        pre = guest.fio_command('/dev/ublkb7', g, 'pre.json', stage='precondition')
        self.assertIn('--verify=crc32c', pre)
        self.assertIn('--do_verify=1', pre)

    def test_internal_worker_refuses_unguarded_invocation(self):
        with tempfile.TemporaryDirectory(dir=ROOT / '.scratch') as directory:
            request = Path(directory) / 'request.json'
            request.write_text('{}')
            result = subprocess.run(['python3', '-B', str(ROOT / 'scripts/batch-copy-guest.py'),
                                     '--trial-worker', str(request), '/dev/sda', '1', str(request)],
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('authorized disposable-guest session', result.stderr)

    def test_profile_enter_args_and_count_are_distinct(self):
        trace = '123 io_uring_enter(6, 32, 1, IORING_ENTER_GETEVENTS, NULL, 8) = 32\n'
        trace += '123 io_uring_enter(6, 0, 1, IORING_ENTER_GETEVENTS, NULL, 8) = 0\n'
        trace += ' 90.00 0.001 500 2 io_uring_enter\n 10.00 0.0001 100 1 write\n'
        metrics = guest.parse_perf(trace)
        self.assertEqual(metrics['syscalls'], 3)
        self.assertEqual(metrics['io_uring_enter'], 2)
        self.assertEqual(metrics['submitted_sqes'], 32)
        with self.assertRaises(ValueError):
            guest.parse_perf('90.00 0.001 500 2 io_uring_enter')


if __name__ == '__main__':
    unittest.main()
