import importlib.util
from pathlib import Path
import unittest

spec=importlib.util.spec_from_file_location('mode_report', Path(__file__).with_name('report.py'))
report=importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


class PairedTest(unittest.TestCase):
    def samples(self):
        return [dict(block=b, position=p, arm=a, iops=v) for b, values in
                enumerate([[100, 200, 200, 100], [400, 400, 400, 400]])
                for p, (a,v) in enumerate(zip('ABBA', values))]

    def test_pairs_normalize_drift_before_combining(self):
        ratio, blocks=report.paired(self.samples(), 2)
        self.assertEqual(blocks, [2,1])
        self.assertAlmostEqual(ratio, 2**.5)

    def test_missing_or_reordered_samples_rejected(self):
        s=self.samples()
        with self.assertRaisesRegex(ValueError, 'ordered ABBA'):
            report.paired(s[:2]+s[3:], 2)
        s[1],s[2]=s[2],s[1]
        with self.assertRaisesRegex(ValueError, 'ordered ABBA'):
            report.paired(s, 2)

    def test_failed_or_absent_guest_rejected(self):
        for records in [[], [{'kind':'finished','data':{'ok':False}}]]:
            with self.assertRaisesRegex(ValueError, 'finish successfully'):
                report.validate(records)


if __name__=='__main__':
    unittest.main()
