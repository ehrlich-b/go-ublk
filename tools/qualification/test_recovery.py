"""Independent corruption checks for the recovery evidence contract."""
import copy
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

import pm_gate as gate


class RecoveryTests(unittest.TestCase):
    def test_evidence_and_negative_controls(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            repo = root / 'source'
            repo.mkdir()
            subprocess.run(['git', 'init', '-q', str(repo)], check=True)
            source = repo / 'input.txt'
            source.write_text('frozen input\n')
            subprocess.run(['git', '-C', str(repo), 'add', '.'], check=True)
            subprocess.run(['git', '-C', str(repo), '-c', 'user.name=Fixture', '-c',
                            'user.email=fixture@example.invalid', 'commit', '-qm', 'Freeze input.'], check=True)
            manifest = {'version': 1, 'kind': 'recovery', 'inputs': [
                {'path': str(source), 'sha256': gate.sha(source)}], 'snapshots': [
                {'path': str(repo), 'head': gate.git(repo, 'rev-parse', 'HEAD'),
                 'tree': gate.git(repo, 'rev-parse', 'HEAD^{tree}'),
                 'branch': gate.git(repo, 'branch', '--show-current')}], 'jobs': [
                {'id': 'negative', 'argv': ['/bin/sh', '-c', 'echo oracle-mismatch; exit 3'],
                 'env': {'PATH': '/usr/bin:/bin'}, 'cwd': str(repo), 'timeout': 5,
                 'expected_exit': 3, 'diagnostic': 'oracle-mismatch', 'outputs': [str(source)]}]}
            path = root / 'manifest.json'
            gate.write(path, manifest)
            manifest = gate.load(path)
            out = gate.execute(manifest, root / 'out')
            packet = json.loads((out / 'packet.json').read_text())
            gate.verify_rows(manifest, packet, out)
            mutations = [('missing job', lambda p: p['results'].clear()),
                         ('timeout', lambda p: p['results'][0].update(timed_out=True)),
                         ('unexpected exit', lambda p: p['results'][0].update(exit_code=0)),
                         ('stale manifest', lambda p: p.update(manifest_sha256='bad')),
                         ('incorrect classification', lambda p: p['results'][0].update(classification='completed'))]
            for reason, mutate in mutations:
                damaged = copy.deepcopy(packet)
                mutate(damaged)
                with self.subTest(reason=reason), self.assertRaisesRegex(ValueError, reason):
                    gate.verify_rows(manifest, damaged, out)
            (out / 'negative.log').write_text('forged\n')
            with self.assertRaisesRegex(ValueError, 'log hash mismatch'):
                gate.verify_rows(manifest, packet, out)
            wrong = copy.deepcopy(manifest)
            wrong['snapshots'][0]['head'] = '0' * 40
            with self.assertRaisesRegex(ValueError, 'candidate head mismatch'):
                gate.validate(wrong)
            source.write_text('changed\n')
            with self.assertRaisesRegex(ValueError, 'input hash mismatch'):
                gate.validate(manifest)
            source.write_text('frozen input\n')
            wrong = copy.deepcopy(manifest)
            wrong['jobs'].append(wrong['jobs'][0])
            with self.assertRaisesRegex(ValueError, 'duplicate job'):
                gate.validate(wrong)
            wrong = copy.deepcopy(manifest)
            wrong['jobs'][0]['argv'] = ['/bin/sh', '-c', 'echo oracle-mismatch; exit 0']
            with self.assertRaisesRegex(ValueError, 'unexpected exit'):
                gate.execute(wrong, root / 'bad-control')
            wrong = copy.deepcopy(manifest)
            wrong['jobs'][0].update(argv=['/bin/sleep', '10'], timeout=0.05)
            with self.assertRaisesRegex(ValueError, 'timeout'):
                gate.execute(wrong, root / 'timeout')
            wrong = copy.deepcopy(manifest)
            wrong['jobs'][0]['diagnostic'] = 'offset-mismatch'
            damaged = copy.deepcopy(packet)
            (out / 'negative.log').write_text('oracle-mismatch\n')
            damaged['results'][0]['log_sha256'] = gate.sha(out / 'negative.log')
            with self.assertRaisesRegex(ValueError, 'missing diagnostic'):
                gate.verify_rows(wrong, damaged, out)
            (out / 'negative-artifacts/0').write_text('corrupted output')
            with self.assertRaisesRegex(ValueError, 'output hash mismatch'):
                gate.verify_rows(manifest, damaged, out)


if __name__ == '__main__':
    unittest.main()
