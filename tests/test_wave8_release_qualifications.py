"""Supplemental gate fixtures are synthetic; never product acceptance."""
import copy
import json
from pathlib import Path
import tempfile
import unittest

from test_wave8_release_evidence import w, materialize, ROOT


class QualificationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.expected = w.eligibility(cls.policy)
        cls.events = json.loads((ROOT / 'tests/fixtures/wave8-release/events.json').read_text())
        cls.mechanics = w.release_mechanics(cls.policy, cls.events)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(dir=ROOT / '.scratch/tmp')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / 'supplement'
        self.root.mkdir()
        self.identity = dict(self.expected, binaries={'ublk-loop':w.sha(b'FIXTURE loop'),'ublk-suite':w.sha(b'FIXTURE suite')})
        self.put('FIXTURE-ONLY.txt', 'Synthetic qualification parser fixture only.\n')
        packet = materialize(self.root / 'models', self.identity)
        log = (packet / 'unit.log').read_text()
        commands = []
        steps = ['format','vet','unit','race'] + self.policy['release_fuzz'] + ['suite-build']
        for name in steps:
            if name == 'format':
                command = ['gofmt','-l'] + sorted(path for path in self.identity['files'] if path.endswith('.go'))
            elif name == 'vet':
                command = ['go','vet','./...']
            elif name in ('unit','race','suite-build'):
                command = ['make','-j1',{'unit':'test-unit','race':'test-race','suite-build':'suite'}[name]]
            else:
                command = ['go','test','-p=2','-parallel=2','-run=^$','-fuzz=^'+name+'$', '-fuzztime=60s',
                           './internal/queue' if name == 'FuzzEngine' else './internal/uapi']
            text = log if name in ('unit','race') else (
                'fuzz: elapsed: 60s, execs: 500 (8/sec), new interesting: 0 (total: 8)\nPASS\n' if name in self.policy['release_fuzz'] else '')
            path = 'release/' + name + '.log'
            self.put(path, text)
            commands.append(dict(gate=name, command=command, returncode=0, elapsed_seconds=61 if name.startswith('Fuzz') else 1, log=path))
        self.put('release/go.txt', 'go version go1.25.1 linux/amd64\n')
        release = dict(status='COMPLETE',native=True,commands=commands,go_file='release/go.txt',
                       suite_binary_sha256=self.identity['binaries']['ublk-suite'])
        inventory = w.suite_registry(self.policy)
        suite_rows = [dict(test=name,status='pass',duration_s=.01) for name in inventory]
        runs, evidence = [], {}
        for name in w.broad_matrix_rows(self.policy):
            prefix = 'matrix/' + name
            self.put(prefix + '/suite-list.log', '\n'.join(inventory)+'\n')
            self.put(prefix + '/suite.log', ''.join(json.dumps(row)+'\n' for row in suite_rows))
            for kind in ('before','after','delta'):
                self.put(prefix + '/dmesg-'+kind+'.txt', '' if kind == 'delta' else 'fixture boot\n')
            self.put(prefix + '/cleanup.json', json.dumps(dict(verified=True,registrations_after=[],blocks_after=[])))
            results = suite_rows + [dict(test='unit/root',status='pass',duration_s=.01,detail='14 pass, 0 fail, 0 skip')]
            runs.append(dict(id=name,status='pass',ublk_drv=True,oops=False,arch='x86_64',kernel='6.12.1',
                             results=results,summary=dict(pass_=len(results),fail=0,error=0)))
            evidence[name] = dict(binding=self.bind(self.identity),directory=prefix)
        self.put('matrix.json', json.dumps(dict(go_ublk_commit=self.identity['candidate'],runs=runs)))
        arm = dict(self.identity, architecture='arm64', binaries={'ublk-loop':w.sha(b'FIXTURE arm loop'),
                                                                 'ublk-suite':w.sha(b'FIXTURE arm suite')})
        arm_path = materialize(self.root / 'arm64', arm)
        (arm_path/'kernel.txt').write_text((arm_path/'kernel.txt').read_text().replace('x86_64','aarch64'))
        (arm_path/'go.txt').write_text('go version go1.25.1 linux/arm64\n')
        systemd_names = ['mounted/writer','mounted/crash','mounted/upgrade','mounted/shutdown-reboot']
        systemd = [dict(test=name,status='pass',duration_s=1,verified_writes=7,io_errors=0,
                       acknowledged_bytes_match=True,cleanup_verified=True,shipped_units_used=True) for name in systemd_names]
        self.put('systemd.jsonl', ''.join(json.dumps(row)+'\n' for row in systemd))
        constructor_names = ['constructor/late-START','constructor/late-END_RECOVERY','constructor/held-handler-cleanup',
                             'constructor/pre-queue-control-failure']
        constructor = [dict(test=name,status='pass',duration_s=1,verified_control_outcomes=2,io_errors=0,
                           fault_injected=True,cleanup_verified=True,storage_retained_until_cleanup=True,
                           final_control_outcome_reconciled=True,backend_users_started=False) for name in constructor_names]
        self.put('constructor.jsonl', ''.join(json.dumps(row)+'\n' for row in constructor))
        self.manifest = dict(schema=1,binding=self.bind(self.identity),gates={
            'release_check':release,
            'broad_kernel_matrix':dict(matrix_file='matrix.json',run_evidence=evidence),
            'native_arm64':dict(identity=arm,directory='arm64',kernel_slot='6.12'),
            'shipped_systemd':dict(results_file='systemd.jsonl',unit_files={name:self.identity['files'][name] for name in
                                  ('examples/systemd/srv-ublk0.mount','examples/systemd/ublk-loop@.service')}),
            'constructor_kernel_fault_injection':dict(results_file='constructor.jsonl')})
        for slot in self.policy['kernels']:
            materialize(self.root/'primary'/slot,self.identity,slot)
        self.seal()

    def put(self, name, text):
        path = self.root / name
        path.parent.mkdir(parents=True,exist_ok=True)
        path.write_text(text)

    def bind(self, identity):
        return {key:identity[key] for key in ('candidate','git_tree','source_sha256','architecture','binaries','policy_sha256')}

    def seal(self):
        self.manifest['raw_sha256'] = {name:digest for name,digest in w.Snapshot(self.root).hashes.items() if name != 'qualification.json'}
        self.put('qualification.json', json.dumps(self.manifest))

    def read(self):
        return w.read_qualifications(self.root,self.identity,self.policy)

    def test_complete_supplement_is_parser_pass_and_fixture_contamination_holds(self):
        qualification = self.read()
        self.assertEqual(qualification['status'],w.PASS,qualification)
        self.assertTrue(qualification['fixture_only'])
        self.assertEqual(len(w.suite_registry(self.policy)),62)
        self.assertEqual(len(qualification['cells']['broad_kernel_matrix']['rows']),47)
        packets = {slot:w.read_packet(self.root/'primary'/slot,self.identity,slot,self.policy) for slot in self.policy['kernels']}
        result = w.decision(self.policy,self.identity,self.expected,packets,self.mechanics,qualifications=qualification)
        self.assertEqual(result['release_policy']['cells']['minimum_go']['status'],w.PASS)
        self.assertEqual(result['outcome'],'HOLD')
        self.assertTrue(result['fixture_only'])

    def test_no_checklist_or_missing_raw_inventory_can_pass(self):
        self.manifest['gates']['release_check'] = {'status':'PASS'}
        self.seal()
        self.assertEqual(self.read()['cells']['release_check']['status'],w.FAIL)
        del self.manifest['raw_sha256']['systemd.jsonl']
        self.put('qualification.json',json.dumps(self.manifest))
        self.assertEqual(self.read()['cells']['admission']['status'],w.FAIL)

    def test_zero_test_and_wrong_release_command_rejected(self):
        self.put('release/unit.log','PASS\nok fixture [no tests to run]\n')
        self.seal()
        self.assertEqual(self.read()['cells']['release_check']['status'],w.FAIL)
        self.manifest['gates']['release_check']['commands'][0]['command'] = ['true']
        self.seal()
        self.assertEqual(self.read()['cells']['release_check']['status'],w.FAIL)

    def test_extended_fuzz_may_not_be_replaced_with_short_packet_fuzz(self):
        self.put('release/FuzzEngine.log','fuzz: elapsed: 15s, execs: 400 (26/sec)\nPASS\n')
        self.seal()
        self.assertEqual(self.read()['cells']['release_check']['status'],w.FAIL)

    def test_historical_and_partial_matrix_rejected(self):
        data = json.loads((self.root/'matrix.json').read_text())
        data['go_ublk_commit'] = '4d9712f0f26e9575349aefc6b0ab87ea143b3ca1'
        self.put('matrix.json',json.dumps(data));self.seal()
        self.assertEqual(self.read()['cells']['broad_kernel_matrix']['status'],w.FAIL)
        data['go_ublk_commit'] = self.identity['candidate'];data['runs'].pop()
        self.put('matrix.json',json.dumps(data));self.seal()
        self.assertEqual(self.read()['cells']['broad_kernel_matrix']['status'],w.FAIL)

    def test_broad_baseline_cleanup_skip_cannot_become_unsupported_with_pass(self):
        name = w.broad_matrix_rows(self.policy)[0]
        path = self.root/'matrix'/name/'suite.log'
        rows = [json.loads(line) for line in path.read_text().splitlines()]
        for row in rows:
            if row['test'] == 'lifecycle/churn-leaks':
                row.update(status='skip',detail='kernel lacks CLEANUP')
        path.write_text(''.join(json.dumps(row)+'\n' for row in rows));self.seal()
        self.assertEqual(self.read()['cells']['broad_kernel_matrix']['status'],w.FAIL)

    def test_systemd_identity_byte_check_and_io_errors_required(self):
        self.manifest['gates']['shipped_systemd']['unit_files']['examples/systemd/srv-ublk0.mount'] = '0'*64
        self.seal()
        self.assertEqual(self.read()['cells']['shipped_systemd']['status'],w.FAIL)
        self.manifest['gates']['shipped_systemd']['unit_files']['examples/systemd/srv-ublk0.mount'] = self.identity['files']['examples/systemd/srv-ublk0.mount']
        rows = [json.loads(line) for line in (self.root/'systemd.jsonl').read_text().splitlines()]
        rows[1]['io_errors'] = 1
        self.put('systemd.jsonl',''.join(json.dumps(row)+'\n' for row in rows));self.seal()
        self.assertEqual(self.read()['cells']['shipped_systemd']['status'],w.FAIL)

    def test_native_arm64_cannot_be_an_amd64_or_cross_build_receipt(self):
        (self.root/'arm64/go.txt').write_text('go version go1.25.1 linux/amd64\n');self.seal()
        self.assertEqual(self.read()['cells']['native_arm64']['status'],w.FAIL)

    def test_late_control_injection_cannot_be_replaced_with_model_or_skip(self):
        rows = [json.loads(line) for line in (self.root/'constructor.jsonl').read_text().splitlines()]
        rows[0]['fault_injected'] = False
        self.put('constructor.jsonl',''.join(json.dumps(row)+'\n' for row in rows));self.seal()
        self.assertEqual(self.read()['cells']['constructor_kernel_fault_injection']['status'],w.FAIL)

    def test_missing_supplement_is_required_unrun(self):
        result = w.read_qualifications(self.root.parent/'absent',self.identity,self.policy)
        self.assertEqual(result['status'],w.UNRUN)

    def test_hypothetical_complete_external_cells_invite_only_bryans_decision(self):
        packets = {slot:dict(status=w.PASS,kernel_slot=slot,fixture_only=False,cells={
            'metadata':w.gate(w.PASS,'hypothetical contract',go_version='1.25.1'),
            'models':w.gate(w.PASS,'hypothetical contract'),'loop':w.gate(w.PASS,'hypothetical contract'),
            'dmesg_cleanup':w.gate(w.PASS,'hypothetical contract'),
            'suite':w.gate(w.PASS,'hypothetical contract',cells={name:w.gate(w.PASS,'hypothetical contract') for name in self.policy['selected_tests']})})
            for slot in self.policy['kernels']}
        # Decision-only oracle: deliberately does not label these as executed
        # tests, write receipts, or assert product acceptance in the package.
        qualification = dict(fixture_only=False,cells={name:w.gate(w.PASS,'hypothetical contract') for name in
            ('release_check','native_arm64','broad_kernel_matrix','shipped_systemd','constructor_kernel_fault_injection','input_preservation')})
        result = w.decision(self.policy,self.identity,self.expected,packets,self.mechanics,qualifications=qualification)
        self.assertEqual(result['outcome'],'eligible-for-Bryan-decision')
        self.assertEqual(result['release_policy']['maintainer'],'Bryan decides policy/support scope and any tag or release')
        self.assertEqual(result['performance']['status'],w.UNRUN)
        self.assertEqual(result['support_scope']['claims']['concurrent_resize']['status'],w.UNRUN)


if __name__ == '__main__':
    unittest.main()
