"""Synthetic structural controls; these fixtures cannot qualify a release."""
import copy
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

import qualification_gaps as gaps
from test_qualification_gaps import HEAD, fixture, ref, write

ROW = 'pm-go-ublk-file-durability'


def paths(value, prefix=()):
    if isinstance(value, dict):
        for key, child in value.items():
            yield prefix + (key,)
            yield from paths(child, prefix + (key,))


def parent(value, path):
    for key in path[:-1]:
        value = value[key]
    return value


class FileEvidenceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(tempfile.mkdtemp(prefix='file-evidence-controls-'))
        cls.base = cls.root / 'synthetic-format-only'
        fixture(cls.base)
        print('Retained file format controls:', cls.root, flush=True)

    def setUp(self):
        self.packet = self.root / self._testMethodName
        shutil.copytree(self.base, self.packet)
        self.claims = gaps.load(self.packet / 'qualification-evidence.json')
        self.record = self.claims['obligations'][ROW]
        self.original = gaps.load(self.packet / self.record['evidence']['path'])
        self.sequence = 0

    def save(self, payload):
        evidence = self.packet / self.record['evidence']['path']
        write(evidence, payload)
        self.record['evidence'] = ref(evidence, self.packet)
        acceptance = self.packet / self.record['acceptance']['path']
        accepted = gaps.load(acceptance)
        accepted['evidence_sha256'] = gaps.digest(evidence)
        write(acceptance, accepted)
        self.record['acceptance'] = ref(acceptance, self.packet)
        write(self.packet / 'qualification-evidence.json', self.claims)

    def result(self, payload, valid=False, cli=False):
        self.save(payload)
        self.sequence += 1
        output = self.packet.parent / (self._testMethodName + '-' + str(self.sequence) + '.json')
        if cli:
            argv = ['python3', str(Path(gaps.__file__)), '--packet', str(self.packet),
                    '--expected-head', HEAD, '--offline', '--out', str(output)]
            process = subprocess.run(argv, capture_output=True, text=True)
            write(output.with_suffix('.command.json'), {'argv': argv, 'cwd': str(Path.cwd()),
                  'exit': process.returncode, 'stdout': process.stdout, 'stderr': process.stderr})
            self.assertEqual(process.returncode, 1, process.stderr)
            result = gaps.load(output)
        else:
            result = gaps.evaluate(self.packet, HEAD)
            write(output, result)
        row = next(r for r in result['obligations'] if r['id'] == ROW)
        self.assertEqual(row['evidence_format_valid'], valid, row['gaps'])
        self.assertEqual(result['format_valid'], valid, result['errors'])
        self.assertEqual(result['status'], 'HOLD')
        self.assertFalse(result['release_qualified'])
        if not valid:
            self.assertTrue(any('file durability' in g or 'evidence' in g or 'identity' in g
                                for g in row['gaps'][:-1]), row['gaps'])

    def exercise(self, payload, path, **measurements):
        target = parent(payload, path)[path[-1]]
        target['measurements'].update(measurements)
        proof = self.packet / target['evidence']['path']
        value = gaps.load(proof)
        value['measurements'] = target['measurements']
        write(proof, value)
        target['evidence'] = ref(proof, self.packet)
        if path[0] == 'events':
            witness_path = self.packet / payload['external_witness']['path']
            witness = gaps.load(witness_path)
            witness['event_evidence_sha256'][path[1]] = target['evidence']['sha256']
            write(witness_path, witness)
            payload['external_witness'] = ref(witness_path, self.packet)

    def test_complete_synthetic_functions_and_cli_hold(self):
        self.result(self.original, valid=True)
        self.result(self.original, valid=True, cli=True)

    def test_each_missing_field_or_reference(self):
        for path in paths(self.original):
            with self.subTest(path=path):
                payload = copy.deepcopy(self.original)
                del parent(payload, path)[path[-1]]
                self.result(payload)

    def test_each_field_null(self):
        for path in paths(self.original):
            with self.subTest(path=path):
                payload = copy.deepcopy(self.original)
                parent(payload, path)[path[-1]] = None
                self.result(payload)

    def test_empty_and_digests_only_cli(self):
        for payload in [{}, {k: v for k, v in self.original.items() if k.endswith('_sha256')}]:
            self.result(payload, cli=True)

    def test_boolean_counts_resealed(self):
        for path in paths(self.original):
            value = parent(self.original, path)[path[-1]]
            if type(value) is int:
                with self.subTest(path=path):
                    payload = copy.deepcopy(self.original)
                    # Rebind proof, so rejection tests integer typing itself.
                    self.exercise(payload, path[:-2], **{path[-1]: bool(value)})
                    self.result(payload)

    def test_stale_result_source_binary_and_witness_bindings(self):
        for artifact in ['mounted_io', 'external_witness', 'independent_oracle']:
            for identity in ['source_sha256', 'binary_sha256']:
                with self.subTest(artifact=artifact, identity=identity):
                    payload = copy.deepcopy(self.original)
                    reference = payload[artifact]['evidence'] if artifact == 'mounted_io' else payload[artifact]
                    path = self.packet / reference['path']
                    data = gaps.load(path)
                    data['identities'][identity] = '0' * 64
                    write(path, data)
                    reference['sha256'] = gaps.digest(path)
                    self.result(payload)

    def test_stale_record_source_binary(self):
        for identity in ['source_sha256', 'binary_sha256']:
            self.record['identities'] = copy.deepcopy(self.claims['obligations']['A1']['identities'])
            self.record['identities'][identity] = '0' * 64
            self.result(self.original)

    def test_bad_witness_hash_and_location_and_controls(self):
        payload = copy.deepcopy(self.original)
        payload['external_witness']['sha256'] = '0' * 64
        self.result(payload, cli=True)
        for key, value in [('location', 'inside-guest'), ('wrong_offset_exit', 0),
                           ('lost_flush_exit', 0), ('flush_acknowledged', True), ('fua_acknowledged', 11)]:
            payload = copy.deepcopy(self.original)
            path = self.packet / payload['external_witness']['path']
            witness = gaps.load(self.base / self.original['external_witness']['path'])
            witness[key] = value
            write(path, witness)
            payload['external_witness'] = ref(path, self.packet)
            self.result(payload)

    def test_explicit_unsupported_requires_bound_evidence(self):
        payload = copy.deepcopy(self.original)
        mode = payload['modes']['zero_copy']
        proof = self.packet / mode['evidence']['path']
        data = gaps.load(proof)
        data['measurements'] = {'unsupported_reason': 'Synthetic kernel lacks zero-copy.'}
        write(proof, data)
        payload['modes']['zero_copy'] = {'status': 'unsupported', 'reason': data['measurements']['unsupported_reason'],
                                         'evidence': ref(proof, self.packet)}
        self.result(payload, valid=True)
        del payload['modes']['zero_copy']['evidence']
        self.result(payload)

    def test_unrun_missing_unsupported_required_exercises(self):
        required = [('mounted_io',), ('flush_fua',), ('teardown',), ('soak',)]
        required += [('events', key) for key in self.original['events']]
        required += [('modes', key) for key in self.original['modes']]
        for path in required:
            for status in ['unrun', 'missing', 'unsupported']:
                with self.subTest(path=path, status=status):
                    payload = copy.deepcopy(self.original)
                    parent(payload, path)[path[-1]] = {'status': status, 'reason': 'Not run.'}
                    self.result(payload, cli=status == 'unrun' and path == ('soak',))

    def test_measured_failures_and_deadlines(self):
        changes = [(('mounted_io',), 'io_errors', 1), (('mounted_io',), 'concurrency', 1),
                   (('modes', 'read_only'), 'writes_rejected', 0),
                   (('flush_fua',), 'flush_verified', 9), (('flush_fua',), 'fua_verified', 9),
                   (('teardown',), 'stop_elapsed_ms', 1001), (('teardown',), 'teardown_elapsed_ms', 1001),
                   (('teardown',), 'devices_after', 1), (('teardown',), 'processes_after', 1),
                   (('teardown',), 'fd_after', 6), (('teardown',), 'fsck_exit', 1),
                   (('soak',), 'duration_seconds', 14399), (('soak',), 'mismatches', 1)]
        changes += [(('events', key), 'lost_acknowledged', 1) for key in self.original['events']]
        for path, key, value in changes:
            with self.subTest(path=path, key=key):
                payload = copy.deepcopy(self.original)
                self.exercise(payload, path, **{key: value})
                self.result(payload)

    def test_no_power_loss_guarantee_from_untested_physical_cache(self):
        payload = copy.deepcopy(self.original)
        payload['supported_persistence']['power_loss_guarantee'] = True
        self.result(payload)
        payload = copy.deepcopy(self.original)
        payload['physical_cache_loss'] = {'status': 'unrun', 'reason': 'Not run.'}
        self.result(payload)

    def test_each_result_and_witness_field_missing_or_null(self):
        for name in ['mounted_io', 'external_witness', 'independent_oracle']:
            original_ref = (self.original[name]['evidence'] if name == 'mounted_io'
                            else self.original[name])
            source = gaps.load(self.base / original_ref['path'])
            for path in paths(source):
                for null in [False, True]:
                    with self.subTest(artifact=name, path=path, null=null):
                        payload = copy.deepcopy(self.original)
                        data = copy.deepcopy(source)
                        if null:
                            parent(data, path)[path[-1]] = None
                        else:
                            del parent(data, path)[path[-1]]
                        artifact = self.packet / original_ref['path']
                        write(artifact, data)
                        if name == 'mounted_io':
                            payload[name]['evidence'] = ref(artifact, self.packet)
                        else:
                            payload[name] = ref(artifact, self.packet)
                        self.result(payload)


class DependencyEvidenceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(tempfile.mkdtemp(prefix='dependency-controls-'))
        cls.base = cls.root / 'format-only'
        fixture(cls.base)
        print('Retained dependency controls:', cls.root, flush=True)

    def test_three_zip_rows_rejected(self):
        packet = self.root / 'three-zip-rows'
        shutil.copytree(self.base, packet)
        dependencies = gaps.load(packet / 'dependency-inputs.json')
        write(packet / 'dependency-inputs.json', [dependencies[2]] * 3)
        sums = packet / 'SHA256SUMS'
        sums.write_text(''.join(f'{gaps.digest(packet / n)}  {n}\n' for n in
                               [line.split('  ', 1)[1] for line in sums.read_text().splitlines()]))
        with self.assertRaisesRegex(ValueError, 'duplicate dependency basename'):
            gaps.inspect_packet(packet, HEAD)

    def test_dependency_variants(self):
        original = gaps.load(self.base / 'dependency-inputs.json')
        variants = []
        for index in range(3):
            variants += [('duplicate-' + str(index), [original[index]] * 3)]
            variants += [('missing-' + str(index), original[:index] + original[index + 1:])]
            changed = copy.deepcopy(original)
            changed[index]['sha256'] = '0' * 64
            variants += [('conflicting-' + str(index), changed)]
            changed = copy.deepcopy(original)
            changed[index]['input'] = '/arbitrary/unexpected.mod'
            variants += [('unexpected-' + str(index), changed)]
        variants += [('null', None), ('mapping', {}), ('null-row', [None] * 3)]
        for name, dependencies in variants:
            with self.subTest(name=name):
                packet = self.root / name
                shutil.copytree(self.base, packet)
                write(packet / 'dependency-inputs.json', dependencies)
                sums = packet / 'SHA256SUMS'
                # Overwrite this disposable fixture's checksum manifest; retain all rows.
                sums.write_text(''.join(f'{gaps.digest(packet / n)}  {n}\n' for n in
                                       [line.split('  ', 1)[1] for line in sums.read_text().splitlines()]))
                with self.assertRaises(ValueError):
                    gaps.inspect_packet(packet, HEAD)
                out = self.root / (name + '-cli.json')
                argv = ['python3', str(Path(gaps.__file__)), '--packet', str(packet),
                        '--expected-head', HEAD, '--offline', '--out', str(out)]
                process = subprocess.run(argv, capture_output=True, text=True)
                write(self.root / (name + '-command.json'), {'argv': argv, 'cwd': str(Path.cwd()),
                      'exit': process.returncode, 'stdout': process.stdout, 'stderr': process.stderr})
                self.assertEqual(process.returncode, 1, process.stderr)
                report = gaps.load(out)
                self.assertFalse(report['format_valid'])
                self.assertTrue(report['errors'])
                self.assertFalse(report['release_qualified'])

    def test_each_dependency_checksum_row_required(self):
        for suffix in ['mod', 'info', 'zip']:
            packet = self.root / ('no-sum-' + suffix)
            shutil.copytree(self.base, packet)
            path = packet / 'SHA256SUMS'
            path.write_text(''.join(line + '\n' for line in path.read_text().splitlines()
                                    if not line.endswith('v0.28.0.' + suffix)))
            with self.assertRaisesRegex(ValueError, 'missing dependency checksum row'):
                gaps.inspect_packet(packet, HEAD)


if __name__ == '__main__':
    unittest.main()
