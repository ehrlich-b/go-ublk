"""Release mechanics and performance are independent from product correctness."""
import copy
import importlib.util
import json
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'scripts'))
spec = importlib.util.spec_from_file_location('wave8_decision', ROOT / 'scripts/wave8-release-evidence.py')
w = importlib.util.module_from_spec(spec)
spec.loader.exec_module(w)
from closeout_common import POLICY, WORKLOADS, CONTROLS, schedule


class DecisionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.expected = w.eligibility(cls.policy)
        cls.events = json.loads((ROOT / 'tests/fixtures/wave8-release/events.json').read_text())
        cls.mechanics = w.release_mechanics(cls.policy, cls.events)
        cls.workflow = w.git_blob(cls.policy['candidate_commit'], '.github/workflows/release.yml').decode()

    def packets(self):
        return {slot: dict(status=w.PASS, kernel_slot=slot, fixture_only=True, cells={
            'metadata':w.gate(w.PASS, 'fixture'), 'models':w.gate(w.PASS, 'fixture'),
            'loop':w.gate(w.PASS, 'fixture'), 'dmesg_cleanup':w.gate(w.PASS, 'fixture'),
            'suite':w.gate(w.PASS, 'fixture', cells={name:w.gate(w.PASS, 'fixture') for name in self.policy['selected_tests']})})
            for slot in self.policy['kernels']}

    def header(self):
        manifest = {'candidate':{'commit':'fixture', 'tree_sha256':'source'}, 'binaries':{'ublk-loop':'hash'}}
        value = {'candidate':'fixture', 'tree_sha256':'source', 'binaries':manifest['binaries'],
                 'manifest_sha256':'manifest', 'status':'COMPLETE', 'policy':POLICY, 'schedule':schedule(),
                 'cpu_cleanup_verified':True, 'attestation':{'quiet_window_confirmed':True,
                  'quiet_window_note':'fixture isolated window', 'kernel_release':'6.12.1', 'performance_window_id':'fixture',
                  'server_cpus':[0,1], 'fio_cpus':[2,3], 'assigned_cpus':[0,1,2,3]}}
        return value, manifest

    def fio(self):
        workload = WORKLOADS[0]
        options = {'rw':'randread','bs':'4k','iodepth':'32','size':str(512<<20),'direct':'1','ioengine':'io_uring'}
        data = {'jobs':[{'error':0,'job options':options, 'read':{'total_ios':15000,'runtime':15000,'iops':1000,
                  'clat_ns':{'bins':{'100':7500,'200':7500}}}, 'write':{'total_ios':0}} for _ in range(2)]}
        return data, workload

    def aa(self):
        result = []
        for control in CONTROLS:
            for workload in WORKLOADS:
                for phase, rounds in [('calibration',[0]),('measured',[1,2,3])]:
                    for number in rounds:
                        for repeat in ('primary','control'):
                            result.append({'entry':{'implementation':control,'phase':phase,'round':number,'repeat':repeat},
                                           'workload':workload['name'],'metrics':{'iops':1000 if repeat=='primary' else 1001}})
        return result

    def test_saved_tag_events_and_exact_notes_pass_offline(self):
        self.assertEqual(self.mechanics['status'], w.PASS, self.mechanics)
        self.assertEqual(self.mechanics['notes']['v0.3.0'], self.mechanics['notes']['v0.3.0-rc.1'])
        self.assertTrue(self.mechanics['cells']['v0.3.0-rc.1']['classification']['prerelease'])
        self.assertFalse(self.mechanics['cells']['v0.3.0+build-with-hyphens']['classification']['prerelease'])

    def test_empty_and_missing_notes_fail(self):
        for tag in ('v0.99.0','v0x3x0','main'):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                w.notes_for_tag('# Changelog\n', '', tag)

    def test_notes_stop_at_next_version(self):
        self.assertEqual(w.notes_for_tag('## v0.3.0\nunique\n## v0.2.0\nold\n', '', 'v0.3.0-rc.1'), 'unique\n')
        self.assertEqual(w.notes_for_tag('', '## v0.2.0\n[link](/history/)\n', 'v0.2.0'),
                         '[link](https://ublk.ehrlich.dev/history/)\n')

    def test_wrong_prerelease_or_latest_flags_fail(self):
        for text in (self.workflow.replace('--latest=false','--latest=true'),
                     self.workflow.replace('--prerelease ','') ,
                     self.workflow.replace('test -s notes.md','true')):
            with self.assertRaises(ValueError):
                w.workflow_classification(text, 'v0.3.0-rc.1')

    def test_saved_event_wrong_sha_and_classification_fail(self):
        for key, value in [('candidate','0'*40),('expected_prerelease',False),('expected_latest',True),('event','workflow_dispatch')]:
            events = copy.deepcopy(self.events)
            events[1][key] = value
            result = w.release_mechanics(self.policy, events)
            self.assertEqual(result['cells']['v0.3.0-rc.1']['status'], w.FAIL)

    def test_unqualified_v1_claim_rejected(self):
        notes = self.mechanics['notes']['v0.3.0'].replace('Experimental APIs have no compatibility promise before v1.', 'v1 ready')
        sources = [w.git_blob(self.policy['candidate_commit'], path).decode() for path in
                   ('MIGRATING.md','docs/FEATURES.md','internal/queue/dispatch.go','go.mod')]
        with self.assertRaises(ValueError):
            w.notes_labels(notes, *sources)

    def test_missing_performance_does_not_erase_correctness_or_fabricate_parity(self):
        identity = dict(self.expected, binaries={'ublk-loop':'a'*64,'ublk-suite':'b'*64})
        result = w.decision(self.policy, identity, self.expected, self.packets(), self.mechanics)
        self.assertEqual(result['correctness']['status'], w.PASS)
        self.assertEqual(result['performance']['status'], w.UNRUN)
        self.assertFalse(result['performance']['parity_claim'])
        self.assertEqual(result['outcome'], 'HOLD')

    def test_performance_failure_does_not_become_correctness_failure(self):
        identity = dict(self.expected, binaries={'ublk-loop':'a'*64,'ublk-suite':'b'*64})
        result = w.decision(self.policy, identity, self.expected, self.packets(), self.mechanics,
                            w.gate(w.FAIL, 'noisy comparison', optional_for_release=True, parity_claim=False))
        self.assertEqual(result['correctness']['status'], w.PASS)
        self.assertEqual(result['performance']['status'], w.FAIL)
        self.assertNotIn('performance', result['release_policy']['cells'])

    def test_wrong_source_identity_invalidates_correctness_and_support_claims(self):
        identity = dict(self.expected, source_sha256='0'*64, binaries={'ublk-loop':'a'*64,'ublk-suite':'b'*64})
        result = w.decision(self.policy, identity, self.expected, self.packets(), self.mechanics)
        self.assertEqual(result['correctness']['status'], w.FAIL)
        self.assertEqual(result['support_scope']['claims']['default_copy']['status'], w.FAIL)
        self.assertEqual(result['outcome'], 'HOLD')

    def test_latency_aa_noise_must_be_checked_separately_from_iops(self):
        samples = self.aa()
        for sample in samples:
            sample['metrics'].update(p50_ns=100,p99_ns=200,p999_ns=300)
        self.assertEqual(w.aa_latency(samples)['status'], w.PASS)
        samples[1]['metrics']['p99_ns'] = 400
        with self.assertRaises(ValueError):
            w.aa_latency(samples)

    def test_decision_rejects_a_slot_relabel_even_when_all_rows_pass(self):
        identity = dict(self.expected, binaries={'ublk-loop':'a'*64,'ublk-suite':'b'*64})
        packets = self.packets()
        packets['6.8']['kernel_slot'] = '6.12'
        result = w.decision(self.policy, identity, self.expected, packets, self.mechanics)
        self.assertEqual(result['correctness']['status'], w.FAIL)

    def test_fixture_receipts_never_qualify_product_release(self):
        result = w.decision(self.policy, self.expected, self.expected, self.packets(), self.mechanics)
        self.assertTrue(result['fixture_only'])
        self.assertEqual(result['release_policy']['cells']['fixture_contamination']['status'], w.UNRUN)

    def test_partial_performance_wrong_binding_and_geometry_rejected(self):
        value, manifest = self.header()
        self.assertEqual(w.performance_header(value, manifest, 'manifest')['status'], w.PASS)
        for key, altered in [('candidate','other'),('binaries',{}),('tree_sha256','other'),('status','RUNNING'),('schedule',[])]:
            changed = dict(value, **{key:altered})
            with self.subTest(key=key), self.assertRaises(ValueError):
                w.performance_header(changed, manifest, 'manifest')

    def test_quiet_window_and_disjoint_cpu_masks_required(self):
        value, manifest = self.header()
        for key, altered in [('quiet_window_confirmed',False),('quiet_window_note',''),('server_cpus',[1,2]),
                             ('fio_cpus',[2,2]),('kernel_release','7.0'),('performance_window_id','')]:
            changed = copy.deepcopy(value)
            changed['attestation'][key] = altered
            with self.subTest(key=key), self.assertRaises(ValueError):
                w.performance_header(changed, manifest, 'manifest')

    def test_raw_fio_rate_histogram_oracle(self):
        data, workload = self.fio()
        self.assertEqual(w.fio_metrics(data, workload), {'iops':2000.,'total_ios':30000,'p50_ns':100,'p99_ns':200,'p999_ns':200})

    def test_fio_reported_rate_geometry_and_partial_histogram_fail(self):
        data, workload = self.fio()
        for mutate in [lambda d:d['jobs'][0]['read'].update(iops=2000),
                       lambda d:d['jobs'][0]['job options'].update(iodepth='64'),
                       lambda d:d['jobs'][0]['read']['clat_ns']['bins'].update({'200':7000}),
                       lambda d:d['jobs'][0]['read'].update(runtime=1000),
                       lambda d:d['jobs'][0].update(error=5)]:
            changed = copy.deepcopy(data)
            mutate(changed)
            with self.assertRaises(ValueError):
                w.fio_metrics(changed, workload)

    def test_aa_pairs_independent_and_noise_ceiling(self):
        samples = self.aa()
        result = w.aa_iops(samples)
        self.assertEqual(result['status'], w.PASS)
        self.assertEqual(len(result['floors_percent']), 18)
        samples[1]['metrics']['iops'] = 2000
        with self.assertRaises(ValueError):
            w.aa_iops(samples)

    def test_aa_missing_duplicate_and_nonfinite_samples_rejected(self):
        samples = self.aa()
        for mutated in (samples[:-1], samples + [samples[0]], copy.deepcopy(samples)):
            if len(mutated) == len(samples):
                mutated[0]['metrics']['iops'] = float('nan')
            with self.assertRaises(ValueError):
                w.aa_iops(mutated)

    def test_derived_cpu_valid_flag_never_substitutes_for_raw_oracle(self):
        cpu = {'valid':True,'before':{},'after':{},'elapsed_seconds':15,'server_usr_seconds':1,
               'server_sys_seconds':1,'cgroup_system_seconds':3}
        self.assertEqual(w.cpu_metrics(cpu, 30000)['status'], w.UNRUN)
        cpu['valid'] = False
        with self.assertRaises(ValueError):
            w.cpu_metrics(cpu, 30000)


if __name__ == '__main__':
    unittest.main()
