"""Original dispatch closeout format: complete, partial and stale fixtures."""
import json
from pathlib import Path
import tempfile
import unittest

from test_wave8_release_evidence import w, ROOT
from closeout_common import BASE, BENCH, BINARIES, LINUX_GATES


class CloseoutFormatTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.policy = w.policy_input()
        cls.expected = w.eligibility(cls.policy)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(dir=ROOT/'.scratch/tmp')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bundle = self.root/'bundle'
        self.bundle.mkdir()
        self.results = self.root/'results'
        self.results.mkdir()
        source = b'FIXTURE-ONLY immutable source export\n'
        files = {'fixture-source.txt':w.sha(source)}
        self.put(self.bundle,'source/fixture-source.txt',source.decode())
        self.put(self.bundle,'harness/fixture.txt','FIXTURE-ONLY harness; never imported\n')
        binaries = {}
        for name in BINARIES:
            self.put(self.bundle,'bin/'+name,'FIXTURE-ONLY '+name+'\n')
            binaries[name] = w.file_hash(self.bundle/'bin'/name)
        artifacts = w.Snapshot(self.bundle).hashes
        self.manifest = dict(schema=1,policy=__import__('closeout_common').POLICY,
            candidate=dict(base=BASE,commit=self.policy['candidate_commit'],files=files,tree_sha256=w.object_hash(files)),
            binaries=binaries,artifacts=artifacts,
            harness=dict(commit=BENCH,files={'fixture.txt':artifacts['harness/fixture.txt']}),references={})
        self.put(self.bundle,'manifest.json',json.dumps(self.manifest))
        self.digest = w.file_hash(self.bundle/'manifest.json')
        self.put(self.bundle,'manifest.sha256',self.digest+'  manifest.json\n')
        self.identity = dict(self.expected,files=files,source_sha256=w.object_hash(files),binaries=binaries)
        self.put(self.results,'FIXTURE-ONLY.txt','Synthetic consumer data, never executed.\n')
        model = json.loads((ROOT/'tests/fixtures/wave8-release/packet.json').read_text())
        log = ''.join('--- PASS: '+name+' (0.01s)\n' for name in model['model_passes'])
        log += '--- PASS: TestDispatchHotPathDoesNotAllocate (0.01s)\nPASS\nok fixture 0.1s\n'
        for name in ['test-unit.log','test-race.log']+[name+'.log' for name in BINARIES[:4]]:
            self.put(self.results,name,log)
        benchmark = ''.join('BenchmarkDispatch'+mode+'-2 10 100.0 ns/op 0 B/op 0 allocs/op\n'
                             for mode in ['Inline','Pool','Auto','Adaptive'] for _ in range(3))+'PASS\n'
        self.put(self.results,'benchmark-dispatch.log',benchmark)
        inventory = w.suite_registry(self.policy)
        self.put(self.results,'suite-list.log','\n'.join(inventory)+'\n')
        self.put(self.results,'suite.log',''.join(json.dumps(dict(test=name,status='pass',duration_s=.01))+'\n' for name in inventory))
        self.put(self.results,'cleanup.json',json.dumps(dict(verified=True,registrations_after=[],blocks_after=[])))
        self.put(self.results,'dmesg-before.txt','fixture boot\n')
        self.put(self.results,'dmesg-after.txt','fixture boot\n')
        self.put(self.results,'dmesg-delta.txt','')
        cpu = ['taskset','-c','0,1,2,3']
        commands = [dict(log=target+'.log',command=cpu+['make','-j1',target],returncode=0) for target in LINUX_GATES]
        commands += [dict(log=name+'.log',command=cpu+[name,'-test.v','-test.timeout=5m','-test.parallel=2'],returncode=0) for name in BINARIES[:4]]
        commands += [dict(log='suite-list.log',command=cpu+['ublk-suite','-list'],returncode=0),
                     dict(log='suite.log',command=cpu+['ublk-suite','-scale','1'],returncode=0)]
        self.receipt = dict(schema=1,status='COMPLETE',candidate=self.identity['candidate'],
            tree_sha256=self.identity['source_sha256'],binaries=binaries,manifest_sha256=self.digest,
            kernel_slot='6.12',kernel_release='6.12.1',cleanup_verified=True,
            diagnostics=dict(known_zero_copy_diagnostic=[],unexpected=[]),commands=commands,
            attestation=dict(disposable=True,fixed_ram_mib=4096,balloon=False,kernel_release='6.12.1',
                             server_cpus=[0,1],fio_cpus=[2,3],assigned_cpus=[0,1,2,3]))
        self.seal()

    def put(self,root,name,text):
        path=root/name;path.parent.mkdir(parents=True,exist_ok=True);path.write_text(text)

    def seal(self):
        self.receipt['raw_sha256']={name:digest for name,digest in w.Snapshot(self.results).hashes.items() if name!='receipt.json'}
        for command in self.receipt['commands']:
            command['sha256']=self.receipt['raw_sha256'][command['log']]
        self.put(self.results,'receipt.json',json.dumps(self.receipt))

    def read(self):
        return w.read_closeout(self.results,self.bundle/'manifest.json',self.identity,'6.12',self.policy)

    def test_complete_original_format_is_parsed_but_mounted_loop_is_missing(self):
        result=self.read()
        self.assertEqual(result['cells']['metadata']['status'],w.PASS,result)
        self.assertEqual(result['cells']['suite']['status'],w.PASS)
        self.assertEqual(result['status'],w.UNRUN)
        self.assertEqual(result['cells']['loop']['status'],w.UNRUN)
        self.assertTrue(result['fixture_only'])
        # A minimal fake source export cannot pass the real immutable candidate
        # identity gate, even though it is structurally valid old-format data.
        self.assertEqual(w.checked(w.identity_gate,self.identity,self.expected)['status'],w.FAIL)

    def test_omitted_registration_fails_despite_old_floor_and_success_exits(self):
        inventory=(self.results/'suite-list.log').read_text().splitlines()[1:]
        rows=(self.results/'suite.log').read_text().splitlines()[1:]
        self.put(self.results,'suite-list.log','\n'.join(inventory)+'\n')
        self.put(self.results,'suite.log','\n'.join(rows)+'\n');self.seal()
        self.assertEqual(self.read()['status'],w.FAIL)

    def test_stale_binary_and_cleanup_failure_fail(self):
        self.receipt['binaries']=dict(self.receipt['binaries'],**{'ublk-loop':'0'*64});self.seal()
        self.assertEqual(self.read()['status'],w.FAIL)
        self.receipt['binaries']=self.identity['binaries']
        self.put(self.results,'cleanup.json',json.dumps(dict(verified=False,registrations_after=['ublkc0'],blocks_after=[])));self.seal()
        self.assertEqual(self.read()['status'],w.FAIL)

    def test_absent_closeout_and_performance_are_required_unrun(self):
        self.assertEqual(w.read_closeout(self.root/'absent',self.bundle/'manifest.json',self.identity,'6.12',self.policy)['status'],w.UNRUN)
        self.assertEqual(w.read_performance(self.root/'absent-perf',self.bundle/'manifest.json',self.identity)['status'],w.UNRUN)

    def test_no_supplied_harness_code_is_imported(self):
        self.put(self.bundle,'harness/lib/cpu.py','raise RuntimeError("SUPPLIED CODE MUST NEVER EXECUTE")\n')
        self.put(self.bundle,'harness/lib/report.py','raise RuntimeError("SUPPLIED CODE MUST NEVER EXECUTE")\n')
        self.assertEqual(self.read()['cells']['metadata']['status'],w.PASS)


if __name__ == '__main__':
    unittest.main()
