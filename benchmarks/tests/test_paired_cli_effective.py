"""Black-box fio evidence cases with independently assembled CLI inputs."""
import copy
from datetime import datetime, timedelta, timezone
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'paired.py'


def cli(optimized, *args):
    argv = [sys.executable, '-B'] + (['-O'] if optimized else []) + [str(SCRIPT), *map(str, args)]
    return subprocess.run(argv, text=True, capture_output=True, check=False)


def sha(data):
    return hashlib.sha256(data).hexdigest()


class EffectiveCLITests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        contract = {'version': 1, 'backend': 'file', 'copy_mode': 'copy', 'queue_count': 1,
                    'queue_depth': 128, 'logical_block_bytes': 512, 'physical_block_bytes': 4096,
                    'capacity_bytes': 131072, 'features': {name: False for name in
                    ('discard', 'flush', 'fua', 'write_zeroes', 'zoned', 'volatile_write_cache')}}
        self.config = {
            'version': 2, 'sources': {'go-ublk': 'a' * 40, 'ublksrv': 'b' * 40},
            'kernel': 'kernel', 'kernel_config_sha256': 'c' * 64,
            'environment': 'host', 'fio_version': 'fio-test', 'placement': 'cpus',
            'servers': {s: {'declarations': [{'argv': ['server-' + s], 'contract': copy.deepcopy(contract)}],
                            'device_identity': 'device-' + s, 'backing_identity': 'backing-' + s}
                        for s in ('go-ublk', 'ublksrv')},
            'queues': [1], 'depths': [1], 'profiles': [['randread', 4096]], 'repeats': 1,
            'size_bytes': 131072, 'seed': 42, 'warmup_seconds': 10, 'measurement_seconds': 60,
            'unsupported': []}
        (self.root / 'config.json').write_text(json.dumps(self.config))
        result = cli(False, 'compile', self.root / 'config.json')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.manifest = json.loads(result.stdout)
        (self.root / 'manifest.json').write_text(result.stdout)
        self.records, self.fios = [], []
        for index, run in enumerate(self.manifest['runs']):
            server = run['server']
            device = self.config['servers'][server]['device_identity']
            opts = {'filename': device, 'rw': 'randread', 'bs': '4096', 'iodepth': '1',
                    'offset': '0', 'size': '131072', 'ioengine': 'libaio', 'direct': '1',
                    'time_based': '1', 'ramp_time': '10', 'runtime': '60', 'randseed': '42'}
            percentiles = {'50.000000': 1, '95.000000': 2, '99.000000': 3, '99.900000': 4}
            iops = 300 if index == 0 else 200
            direction = {'runtime': 60000, 'iops': iops, 'bw_bytes': iops * 4096,
                         'lat_ns': {'percentile': percentiles}, 'clat_ns': {'percentile': percentiles}}
            self.fios.append({'fio version': 'fio-test', 'jobs': [{'jobname': 'worker0', 'error': 0,
                              'job options': opts, 'iodepth_level': {'1': 100}, 'usr_cpu': 1,
                              'sys_cpu': 2, 'read': direction}]})
            start = datetime(2025, 1, 1, tzinfo=timezone.utc) + timedelta(seconds=index * 120)
            receipts = {}
            for phase, timestamp in (('before', '2024-12-31T23:59:00Z'), ('after', '2026-01-01T00:00:00Z')):
                name = run['id'] + '.' + phase + '.receipt.json'
                data = json.dumps({'run_id': run['id'], 'phase': phase, 'timestamp': timestamp,
                                   'passed': True, 'device_identity': device}).encode()
                (self.root / name).write_bytes(data)
                receipts[phase] = {'identity': name, 'sha256': sha(data)}
            self.records.append({'run_id': run['id'], 'raw_identity': run['raw_identity'],
                                 'source': self.config['sources'][server], 'device_identity': device,
                                 'backing_identity': self.config['servers'][server]['backing_identity'],
                                 'observed_server': copy.deepcopy(run['server_declaration']),
                                 'observed_provenance': {k: self.config[k] for k in
                                 ('kernel', 'kernel_config_sha256', 'environment', 'fio_version', 'placement')},
                                 'exit_code': 0, 'synthetic': True, 'correctness': receipts,
                                 'start': start.isoformat(), 'end': (start + timedelta(seconds=70)).isoformat()})

    def verify(self, fios=None, records=None):
        fios = self.fios if fios is None else fios
        records = copy.deepcopy(self.records if records is None else records)
        for record, fio in zip(records, fios):
            data = json.dumps(fio).encode()
            (self.root / record['raw_identity']).write_bytes(data)
            record['raw_sha256'] = sha(data)
        (self.root / 'records.json').write_text(json.dumps(records))
        results = []
        for optimized in (False, True):
            result = cli(optimized, 'verify', self.root / 'manifest.json', self.root / 'records.json', self.root)
            self.assertIn(result.returncode, (0, 1), result.stderr)
            output = json.loads(result.stdout)
            self.assertEqual(result.returncode, 0 if output['complete'] else 1)
            results.append(output)
        self.assertEqual(results[0], results[1])
        return results[0]

    def rejected(self, fio):
        out = self.verify([fio, self.fios[1]])
        self.assertFalse(out['complete'])
        self.assertFalse(out['pairs'])
        self.assertFalse(out['measured'])
        self.assertIn(self.records[0]['run_id'], out['errors'])

    def test_global_schema_and_precedence(self):
        for key, value in [('bssplit', '4096/50:131072/50'), ('rate_iops', '1000'),
                           ('rwmixread', '70'), ('unknown', '1')]:
            with self.subTest(key=key):
                fio = copy.deepcopy(self.fios[0]); fio['global options'] = {key: value}
                self.rejected(fio)
        for value in ('read', 'write'):
            fio = copy.deepcopy(self.fios[0]); fio['global options'] = {'rw': value}
            out = self.verify([fio, self.fios[1]])
            self.assertTrue(out['complete'])  # job rw overrides the global rw
        fio = copy.deepcopy(self.fios[0]); fio['global options'] = {'rw': 'read'}
        del fio['jobs'][0]['job options']['rw']
        self.rejected(fio)  # conflicting global is effective when no job override
        fio = copy.deepcopy(self.fios[0]); opts = fio['jobs'][0]['job options']
        fio['global options'] = {k: opts.pop(k) for k in ('rw', 'bs', 'iodepth', 'ioengine', 'direct', 'time_based', 'ramp_time', 'runtime', 'randseed')}
        out = self.verify([fio, self.fios[1]])
        self.assertTrue(out['complete'])
        self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv'], {'iops': 1.5, 'bandwidth_bytes_per_second': 1.5})
        self.assertEqual(out['pairs'][0]['per_job_latency_ratios_go_over_ublksrv'][0]['directions']['read']['latency_ns']['99.000000'], 1)
        self.assertFalse(out['measured'])

    def test_missing_incompatible_and_types(self):
        for key in ('rw', 'bs', 'filename', 'runtime', 'time_based'):
            with self.subTest(missing=key):
                fio = copy.deepcopy(self.fios[0]); del fio['jobs'][0]['job options'][key]
                self.rejected(fio)
        for key, value in [('rw', 'write'), ('ioengine', 'sync'), ('bs', -1), ('bs', 2**100),
                           ('bs', True), ('bs', 4096.0), ('bs', '9'*1000), ('bs', float('nan')),
                           ('runtime', None), ('runtime', []), ('direct', '01')]:
            with self.subTest(key=key, value=value):
                fio = copy.deepcopy(self.fios[0]); fio['jobs'][0]['job options'][key] = value
                self.rejected(fio)
        for global_opts in ([], None, {'bs': -1}, {'bs': 2**100}, {'bs': True}):
            with self.subTest(global_opts=global_opts):
                fio = copy.deepcopy(self.fios[0]); fio['global options'] = global_opts
                self.rejected(fio)

    def test_actual_evidence_requires_valid_measurements(self):
        records = copy.deepcopy(self.records)
        for record in records:
            record['synthetic'] = False
        out = self.verify(records=records)
        self.assertTrue(out['measured'])
        self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv']['iops'], 1.5)
        fios = copy.deepcopy(self.fios)
        for fio in fios:
            del fio['jobs'][0]['read']['runtime']
        out = self.verify(fios, records)
        self.assertFalse(out['measured'])
        self.assertFalse(out['runs'])
        self.assertFalse(out['pairs'])

    def test_durations_rounding_and_interval(self):
        for runtime in (0, 59998, 60002, 120000, -1, 2**100, 60000.0, '60000', None, float('nan')):
            with self.subTest(runtime=runtime):
                fio = copy.deepcopy(self.fios[0]); fio['jobs'][0]['read']['runtime'] = runtime
                self.rejected(fio)
        for runtime in (59999, 60000, 60001):
            with self.subTest(runtime=runtime):
                fio = copy.deepcopy(self.fios[0]); fio['jobs'][0]['read']['runtime'] = runtime
                self.assertTrue(self.verify([fio, self.fios[1]])['complete'])
        records = copy.deepcopy(self.records)
        records[0]['end'] = (datetime.fromisoformat(records[0]['start']) + timedelta(seconds=69.998)).isoformat()
        out = self.verify(records=records)
        self.assertFalse(out['pairs']); self.assertFalse(out['measured'])
        fio = copy.deepcopy(self.fios[0]); del fio['jobs'][0]['read']['runtime']
        self.rejected(fio)

    def test_server_and_workload_cross_product(self):
        # Both declarations are compatible; forbidden options on either side must
        # prevent a ratio even though the server prerequisite is satisfied.
        for side in (0, 1):
            for option in ('bssplit', 'rate_iops'):
                with self.subTest(side=side, option=option):
                    fios = copy.deepcopy(self.fios)
                    fios[side]['global options'] = {option: '1'}
                    out = self.verify(fios)
                    self.assertFalse(out['complete']); self.assertFalse(out['pairs'])
                    self.assertIn(self.records[side]['run_id'], out['errors'])

        # A valid fio workload cannot rescue either mismatched observation.
        for side in (0, 1):
            records = copy.deepcopy(self.records)
            records[side]['observed_server']['contract']['backend'] = 'null'
            out = self.verify(records=records)
            self.assertFalse(out['complete']); self.assertFalse(out['pairs'])
            self.assertIn(records[side]['run_id'], out['errors'])
        records = copy.deepcopy(self.records)
        records[0]['observed_server'], records[1]['observed_server'] = (
            records[1]['observed_server'], records[0]['observed_server'])
        out = self.verify(records=records)
        self.assertFalse(out['complete']); self.assertFalse(out['pairs'])
        self.assertEqual(set(out['errors']), {record['run_id'] for record in records})

        out = self.verify()
        self.assertTrue(out['complete']); self.assertFalse(out['measured'])
        self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv'],
                         {'iops': 1.5, 'bandwidth_bytes_per_second': 1.5})

    def test_cli_refuses_incompatible_server_contract(self):
        for field, value in (('backend', 'null'), ('copy_mode', 'zero-copy'), ('queue_depth', 64)):
            config = copy.deepcopy(self.config)
            config['servers']['ublksrv']['declarations'][0]['contract'][field] = value
            path = self.root / 'mismatched.json'
            path.write_text(json.dumps(config))
            for optimized in (False, True):
                result = cli(optimized, 'compile', path)
                self.assertEqual(result.returncode, 2)
                self.assertIn('incompatible server contracts', result.stderr)
                self.assertEqual(result.stdout, '')


if __name__ == '__main__':
    unittest.main()
