import importlib.util
from pathlib import Path
import unittest

spec=importlib.util.spec_from_file_location('mode_report', Path(__file__).with_name('report.py'))
report=importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


def capture(kernel, seconds, blocks, random_ratios, read_ratios):
    """Small serial fixture with successful proofs and controllable ABBA samples."""
    records = []

    def add(kind, **data):
        records.append(dict(kind=kind, data=data))

    add('meta', kernel=kernel, seconds=seconds, blocks=blocks, proof_only=False,
        size=report.SIZE, queues=1, depth=64, probe={'features': '0xfffff'})
    add('kernel-log', warnings=[], dmesg='')
    records.append(dict(kind='trace-filter', data=['ublk_copy_user_pages',
        'io_read_fixed', 'io_write_fixed', 'ublk_register_io_buf']))
    modes = report.MODERN if kernel.startswith('7.') else report.LEGACY
    common = ['--direct=1', '--iodepth=32', '--ioengine=io_uring',
              '--numjobs=1', '--size=256m']
    for mode in modes:
        for label, arm in [(mode, mode), (mode+'-control', 'copy')]:
            add('device', label=label, mode=arm, nomerges='2',
                kernel_info={'Features': report.REQUIRED[arm]})
        copied = mode not in ['zero-copy-auto', 'batch-zero-copy-auto', 'shared-memory']
        backend = dict(backend_reads=int(copied), backend_writes=int(copied),
                       shared_alias=int(mode == 'shared-memory'), shared_fallback=0)
        add('proof', mode=mode, verify_ok=True, verify_bytes=report.SIZE, backend=backend,
            kernel_functions=dict(ublk_copy_user_pages=int(copied), io_read_fixed=1,
                                  io_write_fixed=1, ublk_register_io_buf=0))

        def fio(label, command, iops=100, bs=4096):
            read = dict(short_ios=0, drop_ios=0, io_bytes=report.SIZE,
                        runtime=seconds*1000, total_ios=1, iops=iops, bw_bytes=iops*bs)
            add('fio', label=label, ok=True, command=common+command, backend=backend,
                result={'jobs': [dict(error=0, read=read,
                    write=dict(short_ios=0, drop_ios=0, io_bytes=report.SIZE))]})

        fio('verify-'+mode, ['--verify=crc32c', '--do_verify=1', '--verify_fatal=1'])
        for work, ratios in [('randread', random_ratios), ('read', read_ratios)]:
            bs = '4k' if work == 'randread' else '1m'
            command = ['--bs='+bs, '--rw='+work, '--runtime='+str(seconds), '--ramp_time=1']
            if mode == 'shared-memory':
                command.append('--mem=mmapshared:/run/shared-memory.iomem')
            for block, ratio in enumerate(ratios[mode]):
                for pos, arm in enumerate('ABBA'):
                    fio(f'{mode}-{work}-{block}-{pos}-{arm}', command,
                        iops=100 * (ratio if arm == 'B' else 1),
                        bs=4096 if work == 'randread' else 1 << 20)
    add('finished', ok=True)
    return report.validate(records)


class MarkdownTest(unittest.TestCase):
    def run_fixture(self, kernel, seconds, blocks, copy_random, copy_read, scale=1):
        modes = report.MODERN if kernel.startswith('7.') else report.LEGACY
        random = {m: [scale*r for r in [1.25, 1.5] + [1.75]*(blocks-2)] for m in modes}
        read = {m: [scale*r for r in [0.5, 2.0] + [1.0]*(blocks-2)] for m in modes}
        if 'batch-zero-copy-auto' in modes:
            random['batch-zero-copy-auto'] = [2.0, 2.25] + [2.5]*(blocks-2)
        random['copy'], read['copy'] = [copy_random]*blocks, [copy_read]*blocks
        run = capture(kernel, seconds, blocks, random, read)
        run.update(raw_file='fixture/results.log', serial_sha256='0'*64)
        return run

    def test_equal_throughput_floor_and_ratio_ranges_match_validated_rows(self):
        run = self.run_fixture('7.9.1', 5, 3, 1, 1)
        self.assertTrue(all(r['floor'] == 0 for r in run['rows']))
        text = report.markdown([run])
        self.assertIn('A/A floors reached 0.0% for random reads and 0.0% for sequential reads.', text)
        self.assertIn('zero-copy-auto block ratios ranged from 1.250 to 1.750 for random reads '
                      'and 0.500 to 2.000 for sequential reads.', text)
        self.assertIn('batch-zero-copy-auto block ratios ranged from 2.000 to 2.500', text)
        self.assertNotIn('30.7%', text)
        self.assertNotIn('43.4%', text)
        self.assertNotIn('0.639 to 2.945', text)

    def test_each_capture_reports_its_own_timing_and_noise_floor(self):
        modern = self.run_fixture('7.9.1', 5, 3, 1, 1)
        legacy = self.run_fixture('6.16.42', 7, 4, 1.125, 0.8, scale=2)
        text = report.markdown([modern, legacy])
        self.assertIn('Kernel 7.9.1: 5 measured seconds per sample and 3 ordered ABBA blocks', text)
        self.assertIn('Kernel 6.16.42: 7 measured seconds per sample and 4 ordered ABBA blocks', text)
        self.assertIn('Kernel 6.16.42: A/A floors reached 12.5% for random reads '
                      'and 25.0% for sequential reads.', text)
        self.assertIn('zero-copy-auto block ratios ranged from 2.500 to 3.500 for random reads '
                      'and 1.000 to 4.000 for sequential reads.', text)
        self.assertNotIn('three measured seconds', text)
        self.assertNotIn('two block', text)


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
