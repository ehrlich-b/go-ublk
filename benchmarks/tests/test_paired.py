import copy
from datetime import datetime, timedelta, timezone
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

PATH = Path(__file__).resolve().parents[1] / 'paired.py'
spec = importlib.util.spec_from_file_location('paired', PATH)
p = importlib.util.module_from_spec(spec)
spec.loader.exec_module(p)


def fixture(config=None):
    c = copy.deepcopy(config or p.demo_config())
    manifest = p.compile_manifest(c)
    records, raws = [], {}
    for index, run in enumerate(manifest['runs']):
        s = run['server']
        options = {'filename': c['servers'][s]['device_identity'], 'rw': run['cell'][2], 'bs': str(run['cell'][3]),
                   'iodepth': str(run['cell'][1]), 'ioengine': 'libaio', 'direct': '1', 'time_based': '1',
                   'ramp_time': '10', 'runtime': '60', 'randseed': str(c['seed'])}
        if run['cell'][2] == 'randrw': options['rwmixread'] = '70'
        v = 200 if s == 'go-ublk' else 100
        percs = {'50.000000': 1, '95.000000': 2, '99.000000': 3, '99.900000': 4}
        direction = {'runtime': 60000, 'iops': v, 'bw_bytes': v * 4096, 'lat_ns': {'percentile': percs}, 'clat_us': {'percentile': percs}}
        jobs = []
        for w in run['workers']:
            opts = dict(options, offset=str(w['offset']), size=str(w['size']))
            jobs.append({'jobname': w['name'], 'error': 0, 'job options': opts, 'iodepth_level': {'1': 100},
                         'usr_cpu': 1, 'sys_cpu': 2, 'read': direction, 'write': direction})
        raw = json.dumps({'fio version': c['fio_version'], 'jobs': jobs}).encode()
        raws[run['raw_identity']] = raw
        receipts = {}
        for phase, timestamp in (('before','2024-12-31T23:59:00Z'), ('after','2026-01-01T00:00:00Z')):
            name = run['id'] + '.' + phase + '.receipt.json'
            data = {'run_id': run['id'], 'phase': phase, 'timestamp': timestamp, 'passed': True, 'device_identity': c['servers'][s]['device_identity']}
            raws[name] = json.dumps(data).encode()
            receipts[phase] = {'identity': name, 'sha256': p.digest(raws[name])}
        records.append({'run_id': run['id'], 'raw_identity': run['raw_identity'], 'raw_sha256': hashlib.sha256(raw).hexdigest(),
                        'source': c['sources'][s], 'device_identity': c['servers'][s]['device_identity'],
                        'backing_identity': c['servers'][s]['backing_identity'], 'settings': c['servers'][s]['settings'],
                        'observed_provenance': {k: c[k] for k in ('kernel','kernel_config_sha256','environment','fio_version','copy_mode','placement')},
                        'exit_code': 0, 'synthetic': True, 'correctness': receipts,
                        'start': (datetime(2025, 1, 1, tzinfo=timezone.utc) + timedelta(seconds=index*120)).isoformat(),
                        'end': (datetime(2025, 1, 1, tzinfo=timezone.utc) + timedelta(seconds=index*120+70)).isoformat()})
    return manifest, records, raws

class Tests(unittest.TestCase):
    def verify(self, m, r, raw):
        with tempfile.TemporaryDirectory() as d:
            for name, data in raw.items(): (Path(d)/name).write_bytes(data)
            with mock.patch.object(subprocess, 'Popen', side_effect=AssertionError('benchmark execution forbidden')):
                return p.verify(m, r, d)

    def test_complete_matrix_deterministic_and_bounded(self):
        c = p.demo_config(); c.update(queues=[4,1], depths=[128,32,8,1], profiles=[list(x) for x in reversed(p.PROFILES)], repeats=5, size_bytes=524288)
        a = p.compile_manifest(c); self.assertEqual(a, p.compile_manifest(c)); self.assertEqual(len(a['runs']), 1120)
        self.assertEqual(a['runs'][0]['server'], 'go-ublk'); self.assertEqual(a['runs'][2]['server'], 'ublksrv')
        self.assertEqual(a['runs'][0]['command_description']['device'], '<DISPOSABLE_DEVICE:go-ublk>')
        c['repeats'] = 10**9
        with mock.patch.object(p.itertools, 'product', side_effect=AssertionError('allocated')):
            with self.assertRaises(p.Invalid): p.compile_manifest(c)

    def test_synthetic_ratio_units_and_receipts(self):
        m,r,raw = fixture(); out = self.verify(m,r,raw)
        self.assertTrue(out['complete']); self.assertFalse(out['measured']); self.assertEqual(len(out['pairs']),1)
        self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv'], {'iops':2, 'bandwidth_bytes_per_second':2})
        self.assertEqual(out['runs'][0]['jobs'][0]['directions']['read']['completion_latency_ns']['99.000000'], 3000)
        obj = json.loads(raw[m['runs'][1]['raw_identity']]); d = obj['jobs'][0]['read']; del d['bw_bytes']; d['bw'] = 400
        raw[m['runs'][1]['raw_identity']] = json.dumps(obj).encode(); r[1]['raw_sha256'] = p.digest(raw[m['runs'][1]['raw_identity']])
        out = self.verify(m,r,raw); self.assertEqual(out['pairs'][0]['ratios_go_over_ublksrv']['bandwidth_bytes_per_second'], 2)
        raw[r[0]['correctness']['before']['identity']] += b' '; self.assertFalse(self.verify(m,r,raw)['pairs'])

    def test_reject_mismatch_tamper_missing_and_duplicate(self):
        for field, value in [('source','0'*40), ('settings','different'), ('device_identity','changed'), ('exit_code',1), ('observed_provenance',{})]:
            m,r,raw = fixture(); r[0][field] = value; self.assertFalse(self.verify(m,r,raw)['pairs'], field)
        m,r,raw = fixture(); raw[m['runs'][0]['raw_identity']] += b' '; self.assertFalse(self.verify(m,r,raw)['pairs'])
        m,r,raw = fixture(); self.assertFalse(self.verify(m,r[:1],raw)['complete']); self.assertFalse(self.verify(m,r[:1],raw)['pairs'])
        with self.assertRaises(p.Invalid): self.verify(m,r+[r[0]],raw)
        r[0]['run_id']='unsupported'; self.assertRaises(p.Invalid, self.verify, m,r,raw)

    def test_error_bad_json_order_and_overlap(self):
        for raw_value in (b'{', b'null', b'x'*(p.MAX_INPUT+1)):
            m,r,raw = fixture(); raw[m['runs'][0]['raw_identity']] = raw_value; r[0]['raw_sha256'] = p.digest(raw_value)
            self.assertFalse(self.verify(m,r,raw)['pairs'])
        m,r,raw = fixture(); obj=json.loads(raw[m['runs'][0]['raw_identity']]); obj['jobs'][0]['error']=5
        raw[m['runs'][0]['raw_identity']]=json.dumps(obj).encode(); r[0]['raw_sha256']=p.digest(raw[m['runs'][0]['raw_identity']]); result=self.verify(m,r,raw); self.assertFalse(result['pairs']); self.assertEqual(result['observations'][0]['observed_jobs'][0]['error'],5)
        m,r,raw=fixture(); r[1]['start']=r[0]['start']; self.assertFalse(self.verify(m,r,raw)['pairs'])
        m,r,raw=fixture(); r[0]['start'],r[1]['start']=r[1]['start'],r[0]['start']; r[0]['end'],r[1]['end']=r[1]['end'],r[0]['end']; self.assertFalse(self.verify(m,r,raw)['pairs'])

    def test_workload_options_and_recorded_errors(self):
        for option in ('bssplit', 'rate_iops', 'unknown_option'):
            m, r, raw = fixture()
            name = m['runs'][0]['raw_identity']
            obj = json.loads(raw[name]); obj['jobs'][0]['job options'][option] = '1'
            raw[name] = json.dumps(obj).encode(); r[0]['raw_sha256'] = p.digest(raw[name])
            self.assertFalse(self.verify(m, r, raw)['pairs'], option)
        for flag in ('total_err', 'first_error'):
            m, r, raw = fixture()
            name = m['runs'][0]['raw_identity']
            obj = json.loads(raw[name]); obj['jobs'][0][flag] = 7
            raw[name] = json.dumps(obj).encode(); r[0]['raw_sha256'] = p.digest(raw[name])
            out = self.verify(m, r, raw)
            self.assertFalse(out['pairs'], flag)
            self.assertEqual(out['observations'][0]['observed_jobs'][0][flag], 7)

    def test_actual_fio_runtime(self):
        for runtime in (1000, None, '60000'):
            m, r, raw = fixture()
            name = m['runs'][0]['raw_identity']
            obj = json.loads(raw[name]); obj['jobs'][0]['read']['runtime'] = runtime
            raw[name] = json.dumps(obj).encode(); r[0]['raw_sha256'] = p.digest(raw[name])
            self.assertFalse(self.verify(m, r, raw)['pairs'], runtime)

    def test_failed_run_overlap_and_matrix_chronology(self):
        c = p.demo_config(); c['depths'] = [1, 8]
        m, r, raw = fixture(c)
        r[2]['start'], r[2]['end'] = r[0]['start'], r[0]['end']
        r[2]['exit_code'] = 1
        out = self.verify(m, r, raw)
        self.assertFalse(out['pairs']); self.assertIn(r[0]['run_id'], out['errors'])
        m, r, raw = fixture(c)
        for i in range(2):
            r[i]['start'], r[i+2]['start'] = r[i+2]['start'], r[i]['start']
            r[i]['end'], r[i+2]['end'] = r[i+2]['end'], r[i]['end']
        out = self.verify(m, r, raw)
        self.assertFalse(out['complete']); self.assertFalse(out['pairs'])
        m, r, raw = fixture(c); r[2]['start'] = 'unknown'
        self.assertFalse(self.verify(m, r, raw)['pairs'])

    def test_geometry_and_manifest_tamper(self):
        c=p.demo_config(); c['size_bytes']=1; self.assertRaises(p.Invalid,p.compile_manifest,c)
        c=p.demo_config(); c['sources']['go-ublk']=''; self.assertRaises(p.Invalid,p.compile_manifest,c)
        m,r,raw=fixture(); m['runs'][0]['workers'][0]['offset']=1; self.assertRaises(p.Invalid,self.verify,m,r,raw)
        c=p.demo_config(); c['unsupported']=[[1,1,'randread',4096]]; self.assertEqual(p.compile_manifest(c)['runs'],[])
        c['unsupported']=[[1,1,'write',4096]]; self.assertRaises(p.Invalid,p.compile_manifest,c)

    def test_cli_demo(self):
        # The CLI itself executes only Python; no benchmark child is permitted.
        with mock.patch.object(subprocess, 'Popen', side_effect=AssertionError('benchmark execution forbidden')):
            with mock.patch.object(sys, 'argv', [str(PATH),'demo']):
                from io import StringIO
                with mock.patch('sys.stdout', new_callable=StringIO) as out:
                    self.assertEqual(p.main(),0); obj=json.loads(out.getvalue())
        self.assertFalse(obj['measured']); self.assertEqual(obj['real_measurements'],[])

if __name__ == '__main__': unittest.main()
