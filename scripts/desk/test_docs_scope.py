#!/usr/bin/env python3
"""Offline negative controls using the real inventory, compiler, oracle and link checker."""
import importlib.util
import contextlib
import io
import copy
import hashlib
import json
import os
from pathlib import Path
import tempfile
import tarfile
import shutil
import sys
import subprocess
import unittest

import systemd_order

sys.dont_write_bytecode = True
os.environ['PYTHONDONTWRITEBYTECODE'] = '1'
ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location('docs_check', ROOT / 'scripts/desk/docs-check.py')
docs = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docs)


class ScopeControls(unittest.TestCase):
    def setUp(self):
        # Retain failures, sources and logs outside the checkout for diagnosis.
        evidence = ROOT.parent / 'evidence'
        default = evidence / 'docs-controls' if evidence.is_dir() else Path(tempfile.gettempdir())
        base = Path(os.environ.get('DOCS_TEST_OUT', default))
        base.mkdir(parents=True, exist_ok=True)
        self.out = Path(tempfile.mkdtemp(prefix='control-', dir=base))
        self.root = self.out / 'input'
        self.root.mkdir()
        self.runner = docs.Runner(ROOT, self.out)
        (self.out / 'snippets').mkdir()

    def hugo(self):
        """Use a supplied tool or the offline archive retained beside the checkout."""
        supplied = os.environ.get('HUGO')
        if supplied:
            return supplied
        installed = shutil.which('hugo')
        if installed:
            return installed
        lock = json.loads((ROOT / 'scripts/desk/toolchain.json').read_text())
        archive = ROOT.parent / 'evidence' / f"hugo_{lock['hugo']}_linux-amd64.tar.gz"
        docs.require(archive.is_file(), 'pinned Hugo required: set HUGO or retain ' + str(archive))
        docs.require(hashlib.sha256(archive.read_bytes()).hexdigest() == lock['hugo_archive_sha256'],
                     'Hugo archive checksum differs')
        target = self.out / 'hugo'
        with tarfile.open(archive) as stream:
            member = stream.getmember('hugo')
            docs.require(member.isfile(), 'Hugo must be a regular archive member')
            target.write_bytes(stream.extractfile(member).read())
        target.chmod(0o755)
        self.addCleanup(target.unlink)
        self.runner.run([target, 'version'])
        return str(target)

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
                   if r['id'] == 'site/content/go-ublk/backends.md:7')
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
        hugo = self.hugo()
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

    def support_fixture(self):
        for name in (docs.SUPPORT_MAP, docs.SUPPORT_PAGE):
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text((ROOT / name).read_text())
        manifest = json.loads((ROOT / docs.MANIFEST).read_text())
        manifest = {k: v for k, v in manifest.items() if k.startswith(docs.SUPPORT_PAGE + ':')}
        self.assertTrue(manifest, 'support-map fence selection must not be empty')
        (self.root / 'examples.json').write_text(json.dumps(manifest, indent=2))
        return json.loads((self.root / docs.SUPPORT_MAP).read_text()), manifest

    def support_result(self, name, expected, action):
        try:
            action()
            observed = 'PASS'
        except RuntimeError as exc:
            observed = str(exc)
        (self.out / (name + '.json')).write_text(json.dumps(
            dict(case=name, expected=expected, observed=observed), indent=2) + '\n')
        print(f'{name}: expected={expected!r}; observed={observed!r}', flush=True)
        self.assertEqual(observed, expected)

    def test_support_map_two_repo_source_sdk_release_measurement(self):
        data, manifest = self.support_fixture()
        self.assertEqual(len(data['rows']), 2)
        self.support_result('two-repo-map', 'PASS', lambda: docs.inventory(self.root, manifest))
        # Audit all existing fences too; no inventory assertion is relaxed.
        self.assertTrue(docs.inventory(ROOT, json.loads((ROOT / docs.MANIFEST).read_text())))
        row = docs.inventory(ROOT, json.loads((ROOT / docs.MANIFEST).read_text()))
        selected = [r for r in row if r['id'].startswith(docs.SUPPORT_PAGE + ':')]
        self.assertEqual(len(selected), 1)
        docs.execute_example(selected[0], self.runner)

    def test_support_map_missing_classification(self):
        data, manifest = self.support_fixture()
        manifest.clear()
        (self.root / 'examples.json').write_text(json.dumps(manifest))
        self.support_result('missing-classification', 'unclassified code fence: ' + docs.SUPPORT_PAGE + ':1',
                            lambda: docs.inventory(self.root, manifest))

    def test_support_map_missing_fixture(self):
        data, manifest = self.support_fixture()
        (self.root / docs.SUPPORT_MAP).unlink()
        self.support_result('missing-fixture', 'support map fixture required: ' + docs.SUPPORT_MAP,
                            lambda: docs.inventory(self.root, manifest))

    def test_support_map_mixed_source_heads(self):
        data, manifest = self.support_fixture()
        original = copy.deepcopy(data)
        for repo in range(2):
            for kind in ('sdk_head', 'qualification', 'measurement', 'sdk_artifact'):
                with self.subTest(repo=repo, kind=kind):
                    data = copy.deepcopy(original)
                    if kind == 'sdk_head':
                        data['rows'][repo][kind] = 'f' * 40
                        suffix = data['rows'][repo]['repo']
                    else:
                        data['rows'][repo][kind]['source_head'] = 'f' * 40
                        suffix = kind
                    (self.root / docs.SUPPORT_MAP).write_text(json.dumps(data, indent=2))
                    name = f'mixed-head-{repo}-{kind}'
                    # Retain every mutant, including mutations rejected before rendering.
                    (self.out / (name + '-input.json')).write_text(json.dumps(data, indent=2))
                    self.support_result(name, 'mixed source heads: ' + suffix,
                                        lambda: docs.inventory(self.root, manifest))

    def test_support_map_synthetic_labelled_measured(self):
        data, manifest = self.support_fixture()
        for row in data['rows']:
            with self.subTest(repo=row['repo']):
                row['measurement'].update(status='measured', synthetic=True)
                (self.root / docs.SUPPORT_MAP).write_text(json.dumps(data, indent=2))
                (self.out / ('synthetic-measured-' + row['repo'] + '-input.json')).write_text(json.dumps(data, indent=2))
                self.support_result('synthetic-measured-' + row['repo'], 'synthetic result labelled measured',
                                    lambda: docs.inventory(self.root, manifest))
                row['measurement'].update(status='required-unrun', synthetic=False)

    def test_support_map_table_drift(self):
        data, manifest = self.support_fixture()
        page = self.root / docs.SUPPORT_PAGE
        page.write_text(page.read_text().replace('2026-11-13: required-unrun', '2026-11-13: measured', 1))
        self.support_result('table-drift', 'support table differs from audited fixture',
                            lambda: docs.inventory(self.root, manifest))

    def test_support_map_local_docs_fixture(self):
        data, manifest = self.support_fixture()
        docs.inventory(self.root, manifest)
        site = self.root / 'site'
        (site / 'layouts/_default').mkdir(parents=True)
        (site / 'hugo.toml').write_text('baseURL = "/"\ndisableKinds = ["taxonomy", "term", "RSS", "sitemap"]\n')
        (site / 'layouts/_default/baseof.html').write_text('<html><body>{{ block "main" . }}{{ end }}</body></html>')
        (site / 'layouts/_default/single.html').write_text('{{ define "main" }}{{ .Content }}{{ end }}')
        (site / 'layouts/_default/list.html').write_text('{{ define "main" }}{{ .Content }}{{ end }}')
        (site / 'layouts/index.html').write_text('<html><body>Offline support fixture</body></html>')
        # Only local stubs for the two existing internal links, never production.
        for path in ('reference/benchmarks', 'lib-ublk/benchmarks'):
            target = site / 'content' / (path + '.md')
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text('---\ntitle: Fixture link target\n---\nLocal link target only.\n')
        docs.build_site(self.runner, self.hugo(), site, self.out / 'support-site')
        html = (self.out / 'support-site/lib-ublk/compatibility/index.html').read_text()
        for row in data['rows']:
            self.assertIn(row['source_head'], html)
            self.assertIn(row['sdk_sha256'], html)
        self.assertIn('No parity claim', html)


class SystemdOrdering(unittest.TestCase):
    """Source regression only; no systemd, shutdown or device operations."""

    def test_shipped_shutdown_relationships(self):
        result = systemd_order.check_sources(systemd_order.read_sources(ROOT))
        edges = result['unit_shutdown_edges']
        self.assertIn(['user.slice', systemd_order.MOUNT], edges)
        self.assertIn([systemd_order.MOUNT, systemd_order.DAEMON], edges)
        self.assertIn(['documented-consumer.service', systemd_order.MOUNT],
                      result['documented_shutdown_edges'])
        self.assertIn(['documented-backing-daemon.service', 'mounts-for:/var/lib/ublk'],
                      result['documented_shutdown_edges'])
        print('ORDERING ' + json.dumps(result, sort_keys=True), flush=True)

    def test_parser_sections_repetition_reset_and_continuation(self):
        source = ('# After=ignored.service\n[Unit]\nAfter=old.service\nAfter=\n'
                  'After=first.service \\\n second.service\nAfter=third.service\n'
                  '; Before=ignored.service\nRequiresMountsFor=/srv/ublk0\n'
                  '[Service]\nAfter=ignored.service\n')
        self.assertEqual(systemd_order.parse_unit(source), {
            'After': ['first.service', 'second.service', 'third.service'],
            'RequiresMountsFor': ['/srv/ublk0']})

    def test_requires_alone_does_not_order_shutdown(self):
        unit = systemd_order.parse_unit('[Unit]\nRequires=daemon.service\n')
        self.assertEqual(systemd_order.shutdown_edges({'data.mount': unit}), set())

    def test_redundant_acyclic_order(self):
        sources = systemd_order.read_sources(ROOT)
        sources[systemd_order.SERVICE_FILE] = sources[systemd_order.SERVICE_FILE].replace(
            'Before=umount.target', 'Before=umount.target user.slice')
        result = systemd_order.check_sources(sources)
        self.assertIn(['user.slice', systemd_order.DAEMON], result['unit_shutdown_edges'])

    def test_long_disconnected_cycle(self):
        edges = {('a', 'b'), ('b', 'c'), ('c', 'd'), ('d', 'a'), ('x', 'y')}
        with self.assertRaisesRegex(ValueError, 'shutdown ordering cycle: a -> b -> c -> d -> a'):
            systemd_order.check_acyclic(edges)

    def test_parser_rejects_unsupported_dependencies(self):
        with self.assertRaisesRegex(ValueError, 'unsupported dependency syntax'):
            systemd_order.parse_unit('[Unit]\nAfter="quoted.service"')
        with self.assertRaisesRegex(ValueError, 'unfinished dependency continuation'):
            systemd_order.parse_unit('[Unit]\nAfter=foo.service \\')

    def test_empty_selection_fails(self):
        with self.assertRaisesRegex(RuntimeError, 'empty test selection'):
            selected_cases(unittest.TestSuite())

    def test_scope_control_discovery_selection(self):
        loader = unittest.TestLoader()
        loader.testNamePatterns = ['*ScopeControls.test_unclassified_fence']
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            suite = loader.loadTestsFromModule(sys.modules[__name__])
        self.assertEqual(loader.errors, [])
        expected = __name__ + '.ScopeControls.test_unclassified_fence'
        self.assertEqual(selected_cases(suite), [expected])
        self.assertIn('SELECTED_CASE ' + expected, output.getvalue())
        with self.assertRaisesRegex(RuntimeError, '^empty test selection$'):
            load_tests(loader, unittest.TestSuite(), None)

    def mount_sources(self, assignments, filename=systemd_order.SERVICE_FILE):
        sources = systemd_order.read_sources(ROOT)
        self.assertEqual(sources[filename].count('[Unit]\n'), 1)
        sources[filename] = sources[filename].replace('[Unit]\n', '[Unit]\n' + assignments)
        return sources

    def test_real_mount_external_requirement(self):
        result = systemd_order.check_sources(self.mount_sources('RequiresMountsFor=/var/lib/ublk\n'))
        edge = [systemd_order.DAEMON, 'mounts-for:/var/lib/ublk']
        self.assertIn(edge, result['unit_requirements'])
        self.assertIn(edge, result['unit_shutdown_edges'])
        self.assertNotIn(edge, result['documented_requirements'])
        self.assertNotIn(edge, result['documented_shutdown_edges'])
        self.assertIn(dict(unit=systemd_order.DAEMON, source=systemd_order.SERVICE_FILE,
                           directive='RequiresMountsFor', value='/var/lib/ublk',
                           target='mounts-for:/var/lib/ublk'), result['unit_dependency_sources'])
        print('REAL_MOUNT ' + json.dumps(result, sort_keys=True), flush=True)

    def assert_mount_dependencies(self, assignments, expected):
        # Use the mount so /srv/ublk0 is a precise self-cycle when it survives.
        sources = self.mount_sources(assignments, systemd_order.MOUNT_FILE)
        targets = {'/srv/ublk0': systemd_order.MOUNT, '/var/lib/ublk': 'mounts-for:/var/lib/ublk'}
        implicit = sorted([[systemd_order.MOUNT, targets[path]] for path in expected])
        edges, requirements, records, _ = systemd_order.dependency_graph(
            {systemd_order.MOUNT: systemd_order.parse_unit(sources[systemd_order.MOUNT_FILE])},
            {systemd_order.MOUNT: systemd_order.MOUNT_FILE})
        self.assertEqual(sorted(map(list, requirements)), sorted(
            [[systemd_order.MOUNT, systemd_order.DAEMON]] + implicit))
        original_edges = systemd_order.shutdown_edges({systemd_order.MOUNT:
            systemd_order.parse_unit(systemd_order.read_sources(ROOT)[systemd_order.MOUNT_FILE])})
        self.assertEqual(edges, original_edges | set(map(tuple, implicit)))
        self.assertEqual([r for r in records if r['directive'] == 'RequiresMountsFor'],
            [dict(unit=systemd_order.MOUNT, source=systemd_order.MOUNT_FILE,
                  directive='RequiresMountsFor', value=path, target=targets[path])
             for path in sorted(expected)])
        print('REAL_MOUNT_DEPENDENCIES ' + json.dumps(dict(assignments=assignments,
            expected=implicit, actual_requirements=sorted(map(list, requirements)),
            actual_edges=sorted(map(list, edges))), sort_keys=True), flush=True)
        if '/srv/ublk0' in expected:
            with self.assertRaisesRegex(ValueError,
                    r'shutdown ordering cycle: srv-ublk0.mount -> srv-ublk0.mount') as caught:
                systemd_order.check_sources(sources)
            self.assertIn(systemd_order.MOUNT_FILE + ': RequiresMountsFor=/srv/ublk0',
                          str(caught.exception))
        else:
            result = systemd_order.check_sources(sources)
            self.assertEqual(result['unit_requirements'], sorted(
                [[systemd_order.MOUNT, systemd_order.DAEMON]] + implicit))
            ordinary = systemd_order.check_sources(systemd_order.read_sources(ROOT))
            self.assertEqual(result['unit_shutdown_edges'], sorted(
                ordinary['unit_shutdown_edges'] + implicit))
            rows = [row for row in result['unit_dependency_sources']
                    if row['directive'] == 'RequiresMountsFor']
            self.assertEqual(rows, [dict(unit=systemd_order.MOUNT, source=systemd_order.MOUNT_FILE,
                directive='RequiresMountsFor', value=path, target=targets[path]) for path in expected])
            print('REAL_MOUNT_ASSIGNMENT ' + json.dumps(dict(assignments=assignments,
                expected=implicit, actual=result), sort_keys=True), flush=True)

    def test_real_mount_repeated_assignments(self):
        self.assert_mount_dependencies('RequiresMountsFor=/var/lib/ublk\n'
                                       'RequiresMountsFor=/var/lib/ublk\n', ['/var/lib/ublk'])

    def test_real_mount_reset_assignments(self):
        self.assert_mount_dependencies('RequiresMountsFor=/srv/ublk0 /unsupported\n'
                                       'RequiresMountsFor=\nRequiresMountsFor=/var/lib/ublk\n',
                                       ['/var/lib/ublk'])

    def test_real_mount_empty_reset(self):
        self.assert_mount_dependencies('RequiresMountsFor=/srv/ublk0\nRequiresMountsFor=\n', [])

    def test_real_mount_continued_assignments(self):
        self.assert_mount_dependencies('RequiresMountsFor=/var/lib/ublk \\\n /srv/ublk0\n', ['/var/lib/ublk', '/srv/ublk0'])

    def test_real_mount_multiple_paths(self):
        self.assert_mount_dependencies('RequiresMountsFor=/var/lib/ublk /srv/ublk0\n',
                                       ['/var/lib/ublk', '/srv/ublk0'])

    def test_real_mount_repetition_keeps_prior_path(self):
        self.assert_mount_dependencies('RequiresMountsFor=/srv/ublk0\n'
                                       'RequiresMountsFor=/var/lib/ublk\n',
                                       ['/srv/ublk0', '/var/lib/ublk'])

    def test_real_mount_ignores_other_sections_and_comments(self):
        self.assert_mount_dependencies('# RequiresMountsFor=/srv/ublk0\n'
            '; RequiresMountsFor=/unsupported\nRequiresMountsFor=/var/lib/ublk\n'
            '[Service]\nRequiresMountsFor=/srv/ublk0\n[Unit]\n', ['/var/lib/ublk'])

    def test_real_requires_alone_has_no_order(self):
        result = systemd_order.check_sources(self.mount_sources('Requires=srv-ublk0.mount\n'))
        self.assertIn([systemd_order.DAEMON, systemd_order.MOUNT], result['unit_requirements'])
        self.assertNotIn([systemd_order.DAEMON, systemd_order.MOUNT], result['unit_shutdown_edges'])

    def test_real_mount_both_units_external_noncycle(self):
        sources = systemd_order.read_sources(ROOT)
        for filename in (systemd_order.SERVICE_FILE, systemd_order.MOUNT_FILE):
            sources[filename] = sources[filename].replace('[Unit]\n',
                '[Unit]\nRequiresMountsFor=/var/lib/ublk\n')
        result = systemd_order.check_sources(sources)
        expected = sorted([[name, 'mounts-for:/var/lib/ublk']
                           for name in (systemd_order.DAEMON, systemd_order.MOUNT)])
        self.assertEqual(result['unit_requirements'], sorted(
            expected + [[systemd_order.MOUNT, systemd_order.DAEMON]]))
        original = systemd_order.check_sources(systemd_order.read_sources(ROOT))
        self.assertEqual(result['unit_shutdown_edges'], sorted(original['unit_shutdown_edges'] + expected))
        self.assertEqual(result['documented_requirements'], original['documented_requirements'])


def ordering_negative(case):
    def test(self):
        sources = systemd_order.read_sources(ROOT)
        if case.get('remove'):
            del sources[case['file']]
        else:
            self.assertEqual(sources[case['file']].count(case['old']), 1,
                             'negative fixture must change exactly one source directive')
            sources[case['file']] = sources[case['file']].replace(case['old'], case['new'])
        with self.assertRaises(ValueError) as caught:
            systemd_order.check_sources(sources)
        actual = str(caught.exception)
        self.assertIn(case['error'], actual)
        if 'source_error' in case:
            self.assertIn(case['source_error'], actual)
        print('ORDERING_CASE ' + json.dumps(dict(name=case['name'],
              expected=case['error'], actual=actual, result='PASS'), sort_keys=True), flush=True)
    return test


for _case in json.loads((ROOT / 'scripts/desk/fixtures/systemd-order.json').read_text()):
    setattr(SystemdOrdering, 'test_' + _case['name'], ordering_negative(_case))


def selected_cases(suite):
    def flatten(items):
        for item in items:
            if isinstance(item, unittest.TestSuite):
                yield from flatten(item)
            else:
                yield item.id()
    cases = list(flatten(suite))
    if not cases:
        raise RuntimeError('empty test selection')
    return cases


def load_tests(loader, tests, pattern):
    cases = selected_cases(tests)
    print(f'SELECTED {len(cases)} cases', flush=True)
    for name in cases:
        print('SELECTED_CASE ' + name, flush=True)
    return tests


if __name__ == '__main__':
    unittest.main(verbosity=2)
