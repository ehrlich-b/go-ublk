#!/usr/bin/env python3
"""Offline negative controls using the real inventory, compiler, oracle and link checker."""
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import sys
import subprocess
import unittest

sys.dont_write_bytecode = True
os.environ['PYTHONDONTWRITEBYTECODE'] = '1'
ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location('docs_check', ROOT / 'scripts/desk/docs-check.py')
docs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docs)


class ScopeControls(unittest.TestCase):
    def setUp(self):
        # Retain failures, sources and logs outside the checkout for diagnosis.
        base = Path(os.environ.get('DOCS_TEST_OUT', tempfile.gettempdir()))
        base.mkdir(parents=True, exist_ok=True)
        self.out = Path(tempfile.mkdtemp(prefix='control-', dir=base))
        self.root = self.out / 'input'
        self.root.mkdir()
        self.runner = docs.Runner(ROOT, self.out)
        (self.out / 'snippets').mkdir()

    def example(self, source, expected):
        (self.root / 'example.md').write_text('```go\n'+source+'```\n')
        manifest = {'example.md:1':dict(role='run-go', language='go', sha256=docs.sha(source),
                                       reason='Offline control program.', stdout=expected)}
        (self.root / 'examples.json').write_text(json.dumps(manifest, indent=2))
        return docs.inventory(self.root, manifest)[0]

    def test_uncompilable_example(self):
        row = self.example('package main\nfunc main(){ doesNotExist() }\n', '')
        with self.assertRaisesRegex(RuntimeError, 'command exited 1'):
            docs.execute_example(row, self.runner)
        self.assertEqual(row['commands'][0]['exit'], 1)
        self.assertFalse(row['executed'])

    def test_failure_statuses(self):
        failed = self.example('package main\nfunc main(){ broken }\n', '')
        pending = dict(failed, id='later.md:1', commands=[])
        unrun = dict(failed, id='guest.md:1', role='guest', status='UNRUN: guest required', commands=[])
        rows = [failed, pending, unrun]
        with self.assertRaisesRegex(RuntimeError, 'command exited 1'):
            docs.execute_examples(rows, self.runner)
        self.assertTrue(failed['status'].startswith('FAIL:'))
        self.assertEqual(pending['status'], 'BLOCKED: earlier example failed: example.md:1')
        self.assertEqual(pending['commands'], [])
        self.assertEqual(unrun['status'], 'UNRUN: guest required')

    def test_wrong_expected_output(self):
        source = 'package main\nimport "fmt"\nfunc main(){fmt.Println("actual")}\n'
        row = self.example(source, 'actual\n')
        docs.execute_example(row, self.runner)  # Positive control compiles and runs.
        row = self.example(source, 'incorrect\n')
        with self.assertRaisesRegex(RuntimeError, 'wrong expected output'):
            docs.execute_example(row, self.runner)
        self.assertTrue(all(c['exit'] == 0 for c in row['commands']))
        self.assertTrue(row['executed'])

    def test_flush_observes_sync(self):
        manifest = json.loads((ROOT / docs.MANIFEST).read_text())
        row = next(r for r in docs.inventory(ROOT, manifest)
                   if r['id'] == 'site/content/go-ublk/backends.md:6')
        docs.execute_example(row, self.runner)  # Real Sync and injected error both pass.
        self.assertIn('observed file Sync', row['stdout'])
        row['source'] = row['source'].replace('return b.f.Sync()', 'return nil')
        with self.assertRaisesRegex(RuntimeError, 'command exited 2'):
            docs.execute_example(row, self.runner)
        self.assertIn('file backend oracle failed', Path(row['commands'][-1]['log']).read_text())

    def test_artifact_oracle_under_optimization(self):
        folder = self.out / 'compression'
        folder.mkdir()
        (folder / 'report.json').write_text(json.dumps({'logical_bytes': 0, 'seed': 1016}))
        code = ("import importlib.util, pathlib; "
                f"s=importlib.util.spec_from_file_location('docs', {str(ROOT / 'scripts/desk/docs-check.py')!r}); "
                "d=importlib.util.module_from_spec(s); s.loader.exec_module(d); "
                f"d.check_artifacts({{'artifacts':'compression'}}, pathlib.Path({str(self.out)!r}))")
        result = subprocess.run([sys.executable, '-O', '-c', code], text=True, capture_output=True)
        (self.out / 'optimized-oracle.log').write_text(result.stdout + result.stderr)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('RuntimeError: compression logical size or seed differs', result.stderr)

    def test_broken_internal_link(self):
        site = self.root / 'site'
        (site / 'layouts').mkdir(parents=True)
        (site / 'content').mkdir()
        (site / 'hugo.toml').write_text('baseURL = "/"\ndisableKinds = ["taxonomy", "term", "RSS", "sitemap"]\n')
        (site / 'content/_index.md').write_text('---\ntitle: Control\n---\n')
        template = site / 'layouts/index.html'
        template.write_text('<html><body><a href="/">present</a></body></html>')
        hugo = os.environ.get('HUGO', 'hugo')
        docs.build_site(self.runner, hugo, site, self.out / 'good-site')
        template.write_text('<html><body><a href="/missing/">missing</a></body></html>')
        with self.assertRaisesRegex(RuntimeError, 'command exited 1'):
            docs.build_site(self.runner, hugo, site, self.out / 'bad-site')
        self.assertIn('broken link', Path(self.runner.commands[-1]['log']).read_text())

    def test_unclassified_fence(self):
        self.example('package main\nfunc main(){}\n', '')
        manifest = json.loads((self.root / 'examples.json').read_text())
        with (self.root / 'example.md').open('a') as stream:
            stream.write('\n~~~python\nprint("unclassified")\n~~~\n')
        with self.assertRaisesRegex(RuntimeError, 'unclassified code fence'):
            docs.inventory(self.root, manifest)

    def test_changed_or_unclosed_fence(self):
        self.example('package main\nfunc main(){}\n', '')
        manifest = json.loads((self.root / 'examples.json').read_text())
        (self.root / 'example.md').write_text('```go\npackage main\nfunc main(){ broken }\n```\n')
        with self.assertRaisesRegex(RuntimeError, 'source changed'):
            docs.inventory(self.root, manifest)
        (self.root / 'example.md').write_text('```go\npackage main\n')
        with self.assertRaisesRegex(RuntimeError, 'unclosed code fence'):
            docs.inventory(self.root, {})


if __name__ == '__main__':
    unittest.main(verbosity=2)
