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

    def test_matrix_integer_literals_at_compile_and_verify_boundaries(self):
        # Equality with 1 or 4096 must not turn booleans or floats into a cell.
        fields = [('queues', 1), ('depths', 1), ('profile_block', 4096),
                  ('unsupported_queue', 1), ('unsupported_depth', 1),
                  ('unsupported_block', 4096)]
        def assign(config, field, value):
            if field in ('queues', 'depths'):
                config[field] = [value]
            elif field == 'profile_block':
                config['profiles'][0][1] = value
            else:
                cell = [1, 1, 'randread', 4096]
                cell[{'unsupported_queue': 0, 'unsupported_depth': 1, 'unsupported_block': 3}[field]] = value
                config['unsupported'] = [cell]

        records = self.root / 'empty-records.json'
        records.write_text('[]')
        config_path = self.root / 'matrix-config.json'
        manifest_path = self.root / 'matrix-manifest.json'
        for field, valid in fields:
            for value in (True, False, str(valid), float(valid), None, 10**100, 0, -1):
                with self.subTest(field=field, value=value):
                    config = copy.deepcopy(self.config)
                    assign(config, field, value)
                    config_path.write_text(json.dumps(config))
                    manifest = copy.deepcopy(self.manifest)
                    manifest['config'] = config
                    manifest_path.write_text(json.dumps(manifest))
                    for optimized in (False, True):
                        for args in (('compile', config_path), ('verify', manifest_path, records, self.root)):
                            result = cli(optimized, *args)
                            self.assertEqual(result.returncode, 2, (args, result.stderr))
                            self.assertEqual(result.stdout, '')
                            self.assertIn('invalid', result.stderr)
            config = copy.deepcopy(self.config)
            assign(config, field, valid)
            config_path.write_text(json.dumps(config))
            for optimized in (False, True):
                result = cli(optimized, 'compile', config_path)
                self.assertEqual(result.returncode, 0, result.stderr)
                manifest_path.write_text(result.stdout)
                checked = cli(optimized, 'verify', manifest_path, records, self.root)
                self.assertEqual(checked.returncode, 0 if field.startswith('unsupported_') else 1, checked.stderr)
                self.assertEqual(json.loads(checked.stdout)['complete'], field.startswith('unsupported_'))

        for field, values in (('queues', [1, 1]), ('depths', [1, 1]),
                              ('profiles', [['randread', 4096], ['randread', 4096]]),
                              ('unsupported', [[1, 1, 'randread', 4096]] * 2)):
            config = copy.deepcopy(self.config); config[field] = values
            if field == 'unsupported': config['depths'] = [1, 8]
            config_path.write_text(json.dumps(config))
            for optimized in (False, True):
                result = cli(optimized, 'compile', config_path)
                self.assertEqual(result.returncode, 2, (field, result.stderr))
                self.assertEqual(result.stdout, '')

        config = copy.deepcopy(self.config)
        config.update(queues=[4, 1], depths=[128, 32, 8, 1],
                      profiles=[['randread', 131072], ['randread', 16384], ['randread', 4096]],
                      size_bytes=524288, seed=0)
        for server in config['servers'].values():
            contract = server['declarations'][0]['contract']
            contract['capacity_bytes'] = 524288
            second = copy.deepcopy(server['declarations'][0])
            second['contract']['queue_count'] = 4
            server['declarations'].append(second)
        config['unsupported'] = [[4, 128, 'randread', 131072]]
        config_path.write_text(json.dumps(config))
        for optimized in (False, True):
            result = cli(optimized, 'compile', config_path)
            self.assertEqual(result.returncode, 0, result.stderr)
            compiled = json.loads(result.stdout)
            self.assertEqual(len(compiled['runs']), 46)
            self.assertEqual(compiled['unsupported'], config['unsupported'])
            manifest_path.write_text(result.stdout)
            checked = cli(optimized, 'verify', manifest_path, records, self.root)
            self.assertEqual(checked.returncode, 1, checked.stderr)
            self.assertFalse(json.loads(checked.stdout)['complete'])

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

    def verify_raw_token(self, path, token):
        fios = copy.deepcopy(self.fios)
        value = fios[0]
        for key in path[:-1]:
            value = value[key]
        value[path[-1]] = 'NUMERIC_TOKEN_MARKER'
        records = copy.deepcopy(self.records)
        raw = json.dumps(fios[0]).replace('"NUMERIC_TOKEN_MARKER"', token).encode()
        for index, record in enumerate(records):
            data = raw if index == 0 else json.dumps(fios[index]).encode()
            (self.root / record['raw_identity']).write_bytes(data)
            record['raw_sha256'] = sha(data)
        (self.root / 'records.json').write_text(json.dumps(records))
        for optimized in (False, True):
            report_path = self.root / ('report-opt.json' if optimized else 'report.json')
            argv = [sys.executable, '-B'] + (['-O'] if optimized else []) + [str(SCRIPT), 'verify',
                    str(self.root / 'manifest.json'), str(self.root / 'records.json'), str(self.root)]
            with report_path.open('w') as output:
                result = subprocess.run(argv, stdout=output, stderr=subprocess.PIPE, text=True)
            self.assertEqual(result.returncode, 1, result.stderr)
            report = json.loads(report_path.read_text(), parse_constant=lambda s: self.fail(s))
            self.assertFalse(report['complete']); self.assertEqual(report['pairs'], [])
            self.assertEqual(report['observations'][0]['actual_raw_sha256'], sha(raw))
            self.assertIsNone(report['observations'][0]['observed_jobs'])
            self.assertIn('invalid numeric value at ', report['errors'][records[0]['run_id']])
            self.assertIn('["' + str(path[-1]) + '"]', report['errors'][records[0]['run_id']])
            self.assertEqual((self.root / records[0]['raw_identity']).read_bytes(), raw)

    def test_nonfinite_and_overflow_at_nested_fio_fields(self):
        paths = [ ['jobs', 0, 'job options', 'bs'], ['global options', 'bs'],
                  ['jobs', 0, 'iodepth_level', '1'], ['jobs', 0, 'usr_cpu'],
                  ['jobs', 0, 'read', 'iops'],
                  ['jobs', 0, 'read', 'lat_ns', 'percentile', '99.000000'],
                  ['jobs', 0, 'ignored', 'nested'] ]
        for path in paths:
            for token in ('1e400', '-1e400', 'Infinity', '-Infinity', 'NaN', '1e-400', '1' + '0'*101, '1.00000000000000000000000000001e100'):
                with self.subTest(path=path, token=token):
                    # Add otherwise absent containers to exercise even ignored evidence.
                    if path[0] == 'global options':
                        self.fios[0]['global options'] = {}
                    if path[-2:] == ['ignored', 'nested']:
                        self.fios[0]['jobs'][0]['ignored'] = {}
                    self.verify_raw_token(path, token)

    def test_input_boundaries_and_malformed_json(self):
        # Configuration, manifest, records, and receipt all take the same
        # field-specific path before any report or manifest is written.
        cases = [('compile', 'config.json', self.config, ['seed']),
                 ('verify', 'manifest.json', self.manifest, ['config', 'seed']),
                 ('verify', 'records.json', self.records, [0, 'exit_code'])]
        for action, name, obj, path in cases:
            obj = copy.deepcopy(obj); target = obj
            for part in path[:-1]: target = target[part]
            target[path[-1]] = 'TOKEN'
            (self.root / name).write_text(json.dumps(obj).replace('"TOKEN"', '1e400'))
            args = (['compile', self.root / name] if action == 'compile' else
                    ['verify', self.root / 'manifest.json', self.root / 'records.json', self.root])
            for optimized in (False, True):
                result = cli(optimized, *args)
                self.assertEqual(result.returncode, 2); self.assertEqual(result.stdout, '')
                self.assertIn('invalid numeric value at ', result.stderr)
                self.assertIn('["' + str(path[-1]) + '"]', result.stderr)
            # Restore each shared input before the next case.
            (self.root / 'config.json').write_text(json.dumps(self.config))
            (self.root / 'manifest.json').write_text(json.dumps(self.manifest))
            (self.root / 'records.json').write_text(json.dumps(self.records))
        for optimized in (False, True):
            (self.root / 'config.json').write_text('{broken')
            result = cli(optimized, 'compile', self.root / 'config.json')
            self.assertEqual(result.returncode, 2); self.assertEqual(result.stdout, '')
            self.assertIn('invalid JSON', result.stderr)
        # Malformed raw data still produces a complete JSON refusal report,
        # with the hash of the untouched file and no ratio.
        records = copy.deepcopy(self.records)
        for index, record in enumerate(records):
            data = b'{broken' if index == 0 else json.dumps(self.fios[index]).encode()
            (self.root / record['raw_identity']).write_bytes(data)
            record['raw_sha256'] = sha(data)
        (self.root / 'records.json').write_text(json.dumps(records))
        for optimized in (False, True):
            result = cli(optimized, 'verify', self.root / 'manifest.json', self.root / 'records.json', self.root)
            self.assertEqual(result.returncode, 1, result.stderr)
            out = json.loads(result.stdout)
            self.assertFalse(out['pairs']); self.assertIn('invalid fio JSON', out['errors'][records[0]['run_id']])
            self.assertEqual(out['observations'][0]['actual_raw_sha256'], sha(b'{broken'))
        records = copy.deepcopy(self.records)
        receipt = self.root / records[0]['correctness']['before']['identity']
        raw = receipt.read_bytes().replace(b'"passed": true', b'"passed": true, "extra": 1e400')
        receipt.write_bytes(raw); records[0]['correctness']['before']['sha256'] = sha(raw)
        out = self.verify(records=records)
        self.assertIn('["extra"]', out['errors'][records[0]['run_id']]); self.assertFalse(out['pairs'])

    def test_duplicate_members_at_all_json_boundaries(self):
        # Escaped spellings still name the same member after JSON decoding.
        cases = [('compile', 'config.json', self.config, '"seed": 42', '"seed": 42, "s\\u0065ed": 42', 'seed'),
                 ('verify', 'manifest.json', self.manifest, '"seed": 42', '"seed": 42, "seed": 42', 'seed'),
                 ('verify', 'records.json', self.records, '"exit_code": 0', '"exit_code": 0, "exit_code": 0', 'exit_code')]
        for action, name, obj, original, duplicate, key in cases:
            with self.subTest(boundary=name):
                data = json.dumps(obj).replace(original, duplicate, 1)
                self.assertNotEqual(data, json.dumps(obj))
                (self.root / name).write_text(data)
                args = (['compile', self.root / name] if action == 'compile' else
                        ['verify', self.root / 'manifest.json', self.root / 'records.json', self.root])
                for optimized in (False, True):
                    result = cli(optimized, *args)
                    self.assertEqual(result.returncode, 2, result.stderr)
                    self.assertEqual(result.stdout, '')
                    self.assertIn('duplicate JSON member at ', result.stderr)
                    self.assertIn('["' + key + '"]', result.stderr)
                (self.root / name).write_text(json.dumps(obj))

        for token in ('NaN', '-Infinity', '1e400', '4096'):
            for shadow_first in (True, False):
                with self.subTest(token=token, shadow_first=shadow_first):
                    records = copy.deepcopy(self.records)
                    normal = '"bs": "4096"'
                    shadow = '"bs": ' + token
                    duplicate = shadow + ', ' + normal if shadow_first else normal + ', ' + shadow
                    raw = json.dumps(self.fios[0]).replace(normal, duplicate, 1).encode()
                    for index, record in enumerate(records):
                        data = raw if index == 0 else json.dumps(self.fios[index]).encode()
                        (self.root / record['raw_identity']).write_bytes(data)
                        record['raw_sha256'] = sha(data)
                    (self.root / 'records.json').write_text(json.dumps(records))
                    for optimized in (False, True):
                        result = cli(optimized, 'verify', self.root / 'manifest.json', self.root / 'records.json', self.root)
                        self.assertEqual(result.returncode, 1, result.stderr)
                        report = json.loads(result.stdout, parse_constant=lambda s: self.fail(s))
                        self.assertFalse(report['complete']); self.assertEqual(report['pairs'], [])
                        self.assertIn('["jobs"][0]["job options"]["bs"]', report['errors'][records[0]['run_id']])
                        self.assertIsNone(report['observations'][0]['observed_jobs'])
                        self.assertEqual(report['observations'][0]['actual_raw_sha256'], sha(raw))
                        self.assertEqual((self.root / records[0]['raw_identity']).read_bytes(), raw)

        records = copy.deepcopy(self.records)
        receipt = self.root / records[0]['correctness']['before']['identity']
        raw = receipt.read_bytes().replace(b'"passed": true', b'"passed": true, "passed": true')
        receipt.write_bytes(raw); records[0]['correctness']['before']['sha256'] = sha(raw)
        out = self.verify(records=records)
        self.assertIn('duplicate JSON member at $["passed"]', out['errors'][records[0]['run_id']])
        self.assertFalse(out['pairs'])

    def test_numeric_bounds_and_signed_zero(self):
        for value in (1e100, 1e-100, -0.0, 0.0):
            fios = copy.deepcopy(self.fios)
            fios[0]['jobs'][0]['usr_cpu'] = value
            out = self.verify(fios)
            self.assertTrue(out['complete'])
            self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv']['iops'], 1.5)
        fios = copy.deepcopy(self.fios)
        fios[0]['jobs'][0]['read']['iops'] = 1e100
        fios[1]['jobs'][0]['read']['iops'] = 1e-100
        out = self.verify(fios)
        self.assertAlmostEqual(out['pairs'][0]['ratios_go_over_ublksrv']['iops'] / 1e200, 1)
        for bad in (None, True, [], {}, '1'):
            fios = copy.deepcopy(self.fios); fios[0]['jobs'][0]['read']['iops'] = bad
            self.rejected(fios[0])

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
