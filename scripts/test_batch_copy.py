"""Small functional fixtures, never performance evidence or live device I/O."""
import importlib.util
import json
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent.parent


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace('-', '_'), ROOT / 'scripts' / f'{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


plan = load('batch-copy-plan')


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



if __name__ == '__main__':
    unittest.main()
