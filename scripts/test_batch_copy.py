"""Small functional fixtures, never performance evidence or live device I/O."""
import copy
import importlib.util
import json
from pathlib import Path
import unittest
from unittest import mock
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent.parent
(ROOT / '.scratch').mkdir(exist_ok=True)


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
            self.assertEqual({e['number_ios_per_job'] for e in entries[:-2]}, {1048576})
            self.assertEqual({e['number_ios_per_job'] for e in entries[-2:]}, {4096})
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

checker = load('batch-copy-check')


def fio_fixture(g, runtime_ms=10000):
    count = g['number_ios_per_job']
    def stream(n):
        return {'total_ios': n, 'io_bytes': n*g['block_bytes'],
                'clat_ns': {'N': n, 'bins': {'1000': n-n//100, '1000000': n//100}} if n else {}}
    reads = count if g['read_percent'] == 100 else 0 if g['read_percent'] == 0 else count*7//10
    return {'jobs': [{'jobname': 'synthetic-functional-fixture', 'error': 0, 'job_runtime': runtime_ms,
                      'usr_cpu': 2, 'sys_cpu': 3, 'read': stream(reads), 'write': stream(count-reads)}
                     for _ in range(g['fio_jobs'])]}


def result_fixture(directory, *, group='G4', backend='mem', mode='batch'):
    """Constant-sized fake histograms; counts are metadata, no I/O is run."""
    directory = Path(directory)
    cohort = plan.make_cohort(group, '7.1', backend, 1, 32, 4096 if group == 'G4' else 131072,
                              'randread' if group == 'G4' else 'read', 32 if group == 'G4' else 8, mode)
    cohort['schedule'] = plan.schedule(cohort, 3)
    data = plan.generate(kernels=('7.1',), include_g7=False)
    data['cohorts'] = [cohort]
    p = data['provenance']
    p['dirty'] = False
    for index, binary in enumerate(p['binaries'].values()):
        binary['sha256'] = chr(ord('a')+index)*64
    data['dependency']['final_wave3_dispatch_head'] = p['head']
    path = directory / 'plan.json'
    path.write_text(json.dumps(data))
    data['_path'] = str(path)
    marker = {'schema': 1, 'disposable_ublk_guest': True, 'production': False, 'hostname': 'fixture-only',
              'kernel_release': '7.1.9-fixture', 'guest_id': 'synthetic', 'source_head': p['head'],
              'tree_sha256': p['tree_sha256'], 'binary_sha256': {k: v['sha256'] for k,v in p['binaries'].items()},
              'dispatch_head': p['head'], 'quiet_window': {'confirmed': True, 'physical_core_note': 'fixture only'},
              'cpu_affinity': [0,1], 'gomaxprocs': 2, 'panic_on_warn': '0', 'boot_id': 'fixture'}
    manifest = {'schema': 1, 'fixture': True, 'status': 'complete', 'cohort': cohort['id'],
                'plan_sha256': plan.digest(path), 'provenance': p, 'marker': marker, 'guest_kind': 'kvm',
                'kernel_release': marker['kernel_release'], 'guest_root': str(ROOT),
                'probe': {'known': True, 'features': 34817 | 128, 'devices': []}, 'tools': {'strace': True},
                'fio_version': 'synthetic fixture',
                'cli_help': {name: ''.join('  '+flag+' fixture\n' for flag in data['manifest']['cli_help']['required_flags']) if name!='verify' else '  -device fixture\n  -duration fixture\n  -size fixture\n  -seed fixture\n  -direct fixture\n' for name in p['binaries']},
                'build_receipt': {'head': p['head'], 'tree_sha256': p['tree_sha256'],
                         'binaries': {k:v['sha256'] for k,v in p['binaries'].items()}}}
    rows = []
    for sequence, entry in enumerate(cohort['schedule']):
        v = cohort['variants'][entry['variant']]
        row = dict(entry, sequence=sequence, source_head=p['head'], tree_sha256=p['tree_sha256'],
                   kernel_release=marker['kernel_release'], geometry=cohort['geometry'], variant_spec=v,
                   latency_type='fio_completion_clat')
        reason, required = checker.expected_unsupported(entry, cohort, manifest)
        if reason:
            row.update(status='unsupported', reason=reason, capability_required=required,
                       capability_actual=manifest['probe']['features'])
            rows.append(row)
            continue
        g = dict(cohort['geometry'])
        if entry['phase'] == 'profile':
            g['number_ios_per_job'] = 4096
        trial = directory / entry['id']
        trial.mkdir()
        raw_fio = fio_fixture(g, 8800 if entry['variant']=='B' else 10020 if entry['kind']=='pilot' and sequence==1 else 10000)
        metrics = guest.fio_metrics(raw_fio, g)
        before = {'start_ticks': 42, 'exe': str(ROOT / p['binaries']['ublk-'+backend]['path']),
                  'monotonic_ns': 1000000, 'cpu_affinity': [0,1], 'thread_affinities': {'4242':[0,1]}, 'user_ticks': 5, 'system_ticks': 5,
                  'rss_bytes': 1024, 'hwm_bytes': 4096}
        after = dict(before, monotonic_ns=10000000001, user_ticks=15, system_ticks=15)
        cpu = {'before': before, 'after': after, 'clock_ticks': 100, 'kernel_attributed_ns': None,
               'scope': 'fio worker + server process; kernel CPU unmeasured', 'affinity': [0,1],
               'block_before': '0 0 0 0 0 0 0 0 0 0 0', 'block_after': '0 0 0 0 0 0 0 0 0 0 0'}
        bits = data['manifest']['feature_bits']
        info = {'ID': 7, 'State': 'live', 'ServerPID': 4242, 'NumQueues': g['queues'], 'QueueDepth': g['depth'],
                'MaxIOSize': g['max_io_bytes'], 'Features': sum(bits[k] for k in v['requires']) + (bits['AUTO_BUF_REG'] if v['copy']=='zero' and 'AUTO_BUF_REG' not in v['requires'] else 0)}
        effective = {k:g[k] for k in ('queues','depth','size_bytes','max_io_bytes')}
        receipt = {'device': '/dev/ublkb7', 'info': info, 'effective_geometry': effective,
                   'char_inode': 999, 'registration_inode': 888, 'diskseq': '1'}
        cleanup = {'verified': True, 'status': 0, 'stuck': 0, 'registrations_remaining': [], 'method': 'fixture'}
        correctness = {'jobs': [{'error': 0, 'read': {'io_bytes': g['size_bytes']}, 'write': {'io_bytes': g['size_bytes']}}]}
        for name, value in [('timed.fio.json',raw_fio), ('cpu.json',cpu), ('device.json',receipt), ('cleanup.json',cleanup),
                            ('precondition.fio.json',correctness), ('postcondition.fio.json',correctness)]:
            (trial / name).write_text(json.dumps(value))
        metrics.update(kernel_cpu_ns=None, raw_kernel_residual_ns=None,
                       kernel_read_completions=0, kernel_read_bytes=0, kernel_write_completions=0, kernel_write_bytes=0,
                       server_cpu_ns=200000000., cpu_ns_io=(200000000.+metrics['fio_user_ns']+metrics['fio_system_ns'])/metrics['ios'],
                       cpu_scope=cpu['scope'], rss_before_bytes=1024, rss_after_bytes=1024, server_peak_rss_bytes=4096,
                       logical_transport_copy_bytes=metrics['io_bytes'] if v['copy']!='zero' else 0,
                       backend_transfer_bytes=metrics['io_bytes'], measured_memcpy_bytes=None, copy_bytes_status='logical_estimate')
        profile = None
        if entry['phase']=='profile':
            trace = '4242 io_uring_enter(6, 32, 1, IORING_ENTER_GETEVENTS, NULL, 8) = 32\n'
            trace += '90.00 0.001 500 2 io_uring_enter\n10.00 0.0001 100 1 write\n'
            (trial / 'syscalls.txt').write_text(trace)
            profile = guest.parse_perf(trace)
            profile.update(syscalls_per_io=3/metrics['ios'], io_uring_enter_per_io=2/metrics['ios'])
        oracle_text = 'PASS: 42 random ops, final full-device read-back byte-exact (seed=20261010)\n'
        for stage in ('before','after'):
            (trial / f'{stage}.oracle.log').write_text(oracle_text)
        commands = {name:guest.fio_command('/dev/ublkb7',g,trial/(name+'.fio.json'),stage=stage)
                    for name,stage in [('timed','timed'),('warmup','warmup'),('precondition','precondition'),('postcondition','precondition')]}
        commands.update({f'oracle_{stage}':guest.oracle_command(ROOT/p['binaries']['verify']['path'],'/dev/ublkb7',data['manifest']) for stage in ('before','after')})
        row.update(status='complete', oracle_before=guest.oracle_receipt(oracle_text,data['manifest']),
                   oracle_after=guest.oracle_receipt(oracle_text,data['manifest']), oracle_binary_sha256=p['binaries']['verify']['sha256'], metrics=metrics, profile=profile, commands=commands,
                   precondition=guest.correctness(correctness,g['size_bytes']), postcondition=guest.correctness(correctness,g['size_bytes']),
                   cleanup=cleanup, device_receipt=receipt, effective_geometry=effective,
                   binary_sha256=p['binaries']['ublk-'+backend]['sha256'],
                   raw={file.name: {'path':str(file.relative_to(directory)), 'sha256':plan.digest(file)} for file in trial.iterdir()})
        rows.append(row)
    (directory/'manifest.json').write_text(json.dumps(manifest))
    (directory/'rows.json').write_text(json.dumps(rows))
    return data, cohort, rows, manifest


class CheckerTests(unittest.TestCase):
    def fixture(self, directory, **kwargs):
        return result_fixture(directory, **kwargs)

    def test_valid_fixture_inconclusive_and_aa_measured(self):
        with tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
            data,c,rows,m = self.fixture(directory)
            report = checker.validate_bundle(data,c,directory,allow_fixture=True)
            self.assertEqual(report['evidence'],'pass')
            self.assertEqual(report['outcome'],'inconclusive')
            self.assertTrue(report['throughput_signal_beyond_noise'])
            self.assertGreater(report['aa_floor_percent'],0)
            self.assertEqual(report['timed_rows'],11)
            self.assertEqual(report['profile_rows'],2)
            self.assertEqual(report['actual_completed_ios'],11*1048576+2*4096)
            self.assertTrue(report['optimization_retention'].startswith('REQUIRED-UNRUN'))
            with self.assertRaisesRegex(ValueError,'synthetic fixture'):
                checker.validate_bundle(data,c,directory)

    def test_required_rejections(self):
        cases = ['head','binary','queue','capability','clat','row','aa','order','cleanup','cpu','copy','profile','rawhash','planhash','build']
        with tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
            data,c,original,manifest = self.fixture(directory)
            for case in cases:
                rows = copy.deepcopy(original)
                m = copy.deepcopy(manifest)
                row = rows[2]
                if case=='head': row['source_head']='f'*40
                elif case=='binary': row['binary_sha256']='f'*64
                elif case=='queue': row['effective_geometry']['queues']=2
                elif case=='capability': rows[3]['device_receipt']['info']['Features']=0
                elif case=='clat': row['metrics']['latency_type']='full_round_trip'
                elif case=='row': rows.pop()
                elif case=='aa': rows[4]['kind']='primary'
                elif case=='order': rows[2],rows[3]=rows[3],rows[2]
                elif case=='cleanup': row['cleanup']['verified']=False
                elif case=='cpu': row['metrics']['cpu_ns_io']+=1
                elif case=='copy': row['metrics']['measured_memcpy_bytes']=row['metrics']['io_bytes']
                elif case=='profile': row['profile']={'syscalls':0}
                elif case=='rawhash': row['raw']['timed.fio.json']['sha256']='f'*64
                elif case=='planhash': m['plan_sha256']='f'*64
                elif case=='build': m['build_receipt']['head']='f'*40
                (Path(directory)/'rows.json').write_text(json.dumps(rows))
                (Path(directory)/'manifest.json').write_text(json.dumps(m))
                with self.subTest(case=case), self.assertRaises(ValueError):
                    checker.validate_bundle(data,c,directory,allow_fixture=True)

    def test_zero_copy_unsupported_cannot_fall_back(self):
        with tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
            data,c,rows,m = self.fixture(directory,group='G7',mode='zero')
            report=checker.validate_bundle(data,c,directory,allow_fixture=True)
            self.assertEqual(report['outcome'],'unsupported')
            self.assertEqual(report['unsupported_rows'],4)
            rows[3]['status']='complete'
            (Path(directory)/'rows.json').write_text(json.dumps(rows))
            with self.assertRaises(ValueError):
                checker.validate_bundle(data,c,directory,allow_fixture=True)

    def test_floor_suppresses_small_ab_gap(self):
        c=plan.make_cohort('G4','7.1','mem',1,32,4096,'randread',32,'batch')
        c['schedule']=plan.schedule(c,3)
        rows=[]
        for index,e in enumerate(c['schedule']):
            value=100 if e['variant']=='A' else 101
            if e['kind']=='pilot' and index==1: value=103
            rows.append(dict(e,status='complete',metrics={'iops':value}))
        report=checker.compare(c,rows,3)
        self.assertFalse(report['throughput_signal_beyond_noise'])
        self.assertIsNone(report['faster_variant'])

    def test_absent_results_and_mixed_bundle_nonzero(self):
        with tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
            data,c,rows,m=self.fixture(directory)
            with self.assertRaisesRegex(ValueError,'absent results'):
                checker.check(data,Path(directory)/'absent')
            m['cohort']='unknown-cohort'
            (Path(directory)/'manifest.json').write_text(json.dumps(m))
            report,code=checker.check(data,directory)
            self.assertNotEqual(code,0)
            self.assertEqual(report['outcome'],'fail')

    def test_latency_raw_clat_required_and_counts_complete(self):
        g=plan.make_cohort('G4','7.1','mem',1,32,4096,'randread',32,'batch')['geometry']
        raw=fio_fixture(g)
        guest.fio_metrics(raw,g)
        raw['jobs'][0]['read']['lat_ns']=raw['jobs'][0]['read'].pop('clat_ns')
        with self.assertRaisesRegex(ValueError,'clat_ns'):
            guest.fio_metrics(raw,g)
        raw=fio_fixture(g)
        raw['jobs'][0]['read']['total_ios']-=1
        with self.assertRaises(ValueError):
            guest.fio_metrics(raw,g)

class AccountingTests(unittest.TestCase):
    def test_scoped_kernel_cpu_residual_and_no_double_count(self):
        g=plan.make_cohort('G4','7.1','mem',1,32,4096,'randread',32,'batch')['geometry']
        m=guest.fio_metrics(fio_fixture(g,1000),g)
        before={'start_ticks':42,'exe':'/owned/server','user_ticks':10,'system_ticks':20,'rss_bytes':4096,'hwm_bytes':8192}
        after=dict(before,user_ticks=12,system_ticks=23)
        cg1={'path':'/sys/fs/cgroup/measurement','monotonic_ns':1,
             'counters':{'usage_usec':0,'user_usec':0,'system_usec':0}}
        cg2={'path':cg1['path'],'monotonic_ns':2,
             'counters':{'usage_usec':130000,'user_usec':50000,'system_usec':80000}}
        cpu={'before':before,'after':after,'clock_ticks':100,'kernel_attributed_ns':20000000.,
             'cgroup_before':cg1,'cgroup_after':cg2,
             'scope':'fio worker + server + residual kernel in pre-staged exclusive cgroup',
             'block_before':'0 0 0 0 0 0 0 0 0 0 0','block_after':'10 0 80 0 20 0 160 0 0 0 0'}
        value=guest.accounted_metrics(m,cpu,{'backend':'mem','copy':'default'})
        self.assertEqual(value['server_cpu_ns'],50000000.)
        self.assertEqual(value['kernel_cpu_ns'],20000000.)
        self.assertAlmostEqual(value['cpu_ns_io']*m['ios'],120000000.)
        self.assertEqual(value['kernel_read_completions'],10)
        self.assertEqual(value['kernel_read_bytes'],40960)
        self.assertEqual(value['kernel_write_bytes'],81920)
        cpu['cgroup_after']['counters']['system_usec']=50000
        cpu['kernel_attributed_ns']=0
        value=guest.accounted_metrics(m,cpu,{'backend':'loop','copy':'zero'})
        self.assertEqual(value['raw_kernel_residual_ns'],-10000000.)
        self.assertEqual(value['kernel_cpu_ns'],0)
        self.assertEqual(value['logical_transport_copy_bytes'],0)
        self.assertIsNone(value['measured_memcpy_bytes'])
        cpu['cgroup_after']['path']='/sys/fs/cgroup/other'
        with self.assertRaises(ValueError):
            guest.accounted_metrics(m,cpu,{'backend':'loop','copy':'zero'})

    def test_block_counter_reset_and_oracle_failure(self):
        with self.assertRaises(ValueError):
            guest.block_metrics({'block_before':'2 0 1 0 0 0 0 0 0 0 0', 'block_after':'1 0 1 0 0 0 0 0 0 0 0'})
        manifest=json.loads(plan.MANIFEST.read_text())
        command=guest.oracle_command('verify','/dev/ublkb7',manifest)
        self.assertIn('16777216',command)
        self.assertIn('3s',command)
        self.assertIn('2',command)
        for text in ['FAIL (seed=20261010): corruption',
                     'PASS: 0 random ops, final full-device read-back byte-exact (seed=20261010)',
                     'PASS: 42 random ops, final full-device read-back byte-exact (seed=7)']:
            with self.subTest(text=text), self.assertRaises(ValueError):
                guest.oracle_receipt(text,manifest)

    def test_source_and_binary_hash_rejection(self):
        data=plan.generate(kernels=('7.1',),include_g7=False)
        data['provenance']['sources']['backend.go']='f'*64
        with self.assertRaisesRegex(ValueError,'source hash changed'):
            guest.verify_sources(data,clean=False)
        data=plan.generate(kernels=('7.1',),include_g7=False)
        data['provenance']['binaries']['ublk-mem']['sha256']='f'*64
        with self.assertRaisesRegex(ValueError,'binary hash missing or changed'):
            guest.verify_sources(data,clean=False)

builder = load('batch-copy-build')


class FinalContractTests(unittest.TestCase):
    def test_source_binding_rejects_build_time_changes(self):
        snapshot={'head':'a'*40,'tree_sha256':'b'*64,'sources':{'a.go':'c'*64},'dirty':False,
                  'binaries':{'ublk-mem':{'sha256':'d'*64},'ublk-loop':{'sha256':'e'*64},'verify':{'sha256':'f'*64}}}
        receipt=builder.seal(snapshot,copy.deepcopy(snapshot),'go version go1.26.2 darwin/arm64')
        self.assertEqual(receipt['target'],'linux/amd64')
        self.assertEqual(len(receipt['binaries']),3)
        for key,value in [('head','f'*40),('tree_sha256','f'*64),('dirty',True),('sources',{})]:
            changed=copy.deepcopy(snapshot)
            changed[key]=value
            with self.subTest(key=key), self.assertRaisesRegex(ValueError,'source changed during binary build'):
                builder.seal(snapshot,changed,'go version fixture')
        with self.assertRaises(ValueError):
            builder.seal(snapshot,snapshot,'missing compiler')
        with self.assertRaises(ValueError):
            builder.local(ROOT.parent/'outside-the-clone')

    def test_g4_saturates_each_requested_depth(self):
        data=plan.generate(kernels=('7.1',),include_g7=False)
        for depth in (32,64,128):
            rows=[c for c in data['cohorts'] if c['geometry']['depth']==depth]
            self.assertEqual({c['geometry']['fio_depth'] for c in rows},{1,depth})

    def test_pass_fail_inconclusive_are_distinct(self):
        c=plan.make_cohort('G4','7.1','mem',1,32,4096,'randread',32,'batch')
        c['schedule']=plan.schedule(c,3)
        rows=[]
        for e in c['schedule']:
            m={'iops':100 if e['variant']=='A' else 120,'cpu_ns_io':100 if e['variant']=='A' else 90,
               'clat_p50_ns':1000,'clat_p99_ns':1000,'clat_p999_ns':1000,'kernel_cpu_ns':1}
            rows.append(dict(e,status='complete',metrics=m))
        self.assertEqual(checker.compare(c,rows,3)['outcome'],'pass')
        for row in rows:
            if row['variant']=='B': row['metrics']['clat_p999_ns']=2000
        result=checker.compare(c,rows,3)
        self.assertEqual(result['outcome'],'fail')
        self.assertEqual(result['regressions'][0]['metric'],'clat_p999_ns')
        for row in rows: row['metrics']['kernel_cpu_ns']=None
        self.assertEqual(checker.compare(c,rows,3)['outcome'],'inconclusive')

    def test_loop_copy_modes_disclose_actual_transfer_bytes(self):
        for mode in ('user','zero'):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
                data,c,rows,m=result_fixture(directory,group='G7',backend='loop',mode=mode)
                report=checker.validate_bundle(data,c,directory,allow_fixture=True)
                self.assertEqual(report['evidence'],'pass')
                summary=report['summary']['B']
                self.assertEqual(summary['logical_transport_copy_bytes'],0 if mode=='zero' else summary['io_bytes'])
                self.assertEqual(summary['backend_transfer_bytes'],summary['io_bytes'])

    def test_capability_rejection_with_valid_raw_hash(self):
        with tempfile.TemporaryDirectory(dir=ROOT/'.scratch') as directory:
            data,c,rows,m=result_fixture(directory)
            row=rows[3]
            row['device_receipt']['info']['Features']=0
            reference=row['raw']['device.json']
            path=Path(directory)/reference['path']
            path.write_text(json.dumps(row['device_receipt']))
            reference['sha256']=plan.digest(path)
            (Path(directory)/'rows.json').write_text(json.dumps(rows))
            with self.assertRaisesRegex(ValueError,'missing negotiated kernel capability'):
                checker.validate_bundle(data,c,directory,allow_fixture=True)

    def test_missing_pidfd_is_a_precreation_staging_blocker(self):
        with mock.patch.object(guest.os, 'pidfd_open', None, create=True):
            with self.assertRaisesRegex(ValueError,'offline staging blocker before device creation'):
                guest.check_guest_runtime()

    def test_coordinator_contract_and_environment_syntax(self):
        contract=json.loads((ROOT/'scripts/batch-copy-coordinator.json').read_text())
        self.assertFalse(contract['marker_template']['disposable_ublk_guest'])
        self.assertFalse(contract['marker_template']['quiet_window']['confirmed'])
        self.assertIn('--kill-after=45s',contract['bounded_guest_command'])
        self.assertIn('--max-seconds 1800',contract['bounded_guest_command'])
        self.assertIn('FINAL_WAVE3_DISPATCH_HEAD',contract['combined_head_commands'][2])
        for name in ('batch-copy-run.sh','batch-copy-env.sh'):
            result=subprocess.run(['bash','-n',str(ROOT/'scripts'/name)],capture_output=True,text=True)
            self.assertEqual(result.returncode,0,result.stderr)


if __name__ == '__main__':
    unittest.main()
