"""Distinct synthetic proxy files exercise provenance bindings, never live evidence."""
import copy
import hashlib
import itertools
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import qualification_gaps as gaps
from test_qualification_gaps import HEAD, fixture, write

# Declare expectations independently of fixture construction and validator.digest.
BYTES = {
    'v0.28.0.mod': b'SYNTHETIC DEPENDENCY MOD\n',
    'v0.28.0.info': b'SYNTHETIC DEPENDENCY INFO\n',
    'v0.28.0.zip': b'SYNTHETIC DEPENDENCY ZIP\n',
}
EXPECTED = {name: hashlib.sha256(data).hexdigest() for name, data in BYTES.items()}
PROXY = 'proxy/golang.org/x/sys/@v/'


def fixture_identities(packet, expected_head):
    # Construct evidence identities without consulting the validator under test.
    # The shared fixture calls inspect_packet to populate them during setup.
    identities = {'final_sha': expected_head,
                  'toolchain_sha256': '2' * 64}
    for key, name in [('source_sha256', 'source.tar.gz'),
                      ('binary_sha256', 'linux-amd64.tar.gz'),
                      ('dependency_sha256', 'dependency-inputs.json')]:
        identities[key] = hashlib.sha256((packet / name).read_bytes()).hexdigest()
    return gaps.load(packet / 'packet.json'), identities


class DependencyBindingTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(tempfile.mkdtemp(prefix='dependency-binding-controls-'))
        cls.base = cls.root / 'complete-synthetic'
        with patch.object(gaps, 'inspect_packet', side_effect=fixture_identities):
            fixture(cls.base)
        print('Retained distinct dependency controls:', cls.root, flush=True)

    def setUp(self):
        self.sequence = 0

    def packet(self):
        self.sequence += 1
        packet = self.root / (self._testMethodName + '-' + str(self.sequence))
        shutil.copytree(self.base, packet)
        return packet

    def reseal(self, packet, rows=None):
        if rows is not None:
            write(packet / 'dependency-inputs.json', rows)
        sums = packet / 'SHA256SUMS'
        names = [line.split('  ', 1)[1] for line in sums.read_text().splitlines()]
        sums.write_text(''.join(hashlib.sha256((packet / name).read_bytes()).hexdigest()
                                + '  ' + name + '\n' for name in names))
        # Confirm packet checksums independently before testing row bindings.
        for line in sums.read_text().splitlines():
            digest, name = line.split('  ', 1)
            self.assertEqual(digest, hashlib.sha256((packet / name).read_bytes()).hexdigest())

    def cli(self, packet, valid, error=None):
        output = packet.with_suffix('.report.json')
        argv = [sys.executable, str(Path(gaps.__file__)), '--packet', str(packet),
                '--expected-head', HEAD, '--offline', '--out', str(output)]
        process = subprocess.run(argv, capture_output=True, text=True)
        write(packet.with_suffix('.command.json'), {
            'argv': argv, 'cwd': str(Path.cwd()), 'exit': process.returncode,
            'stdout': process.stdout, 'stderr': process.stderr})
        self.assertEqual(process.returncode, 1, process.stderr)
        report = gaps.load(output)
        self.assertEqual(report['format_valid'], valid, report['errors'])
        self.assertEqual(report['status'], 'HOLD')
        self.assertFalse(report['release_qualified'])
        if error:
            self.assertEqual(report['errors'], ['packet integrity: ' + error])

    def reject(self, packet, error):
        with self.assertRaisesRegex(ValueError, '^' + error + '$'):
            gaps.inspect_packet(packet, HEAD)
        self.cli(packet, False, error)

    def test_valid_distinct_file_bindings(self):
        packet = self.packet()
        rows = gaps.load(packet / 'dependency-inputs.json')
        sums = dict((name, digest) for digest, name in
                    (line.split('  ', 1) for line in (packet / 'SHA256SUMS').read_text().splitlines()))
        self.assertEqual(len(set(EXPECTED.values())), 3)
        self.assertEqual(len(rows), 3)
        for row in rows:
            name = Path(row['input']).name
            self.assertEqual((packet / PROXY / name).read_bytes(), BYTES[name])
            self.assertEqual(row['sha256'], EXPECTED[name])
            self.assertEqual(sums[PROXY + name], EXPECTED[name])
        try:
            _, identities = gaps.inspect_packet(packet, HEAD)
        except ValueError as error:
            self.fail('valid distinct-file bindings rejected: ' + str(error))
        self.assertEqual(identities['dependency_sha256'],
                         hashlib.sha256((packet / 'dependency-inputs.json').read_bytes()).hexdigest())
        result = gaps.evaluate(packet, HEAD)
        self.assertTrue(result['format_valid'], result['errors'])
        self.assertEqual(result['status'], 'HOLD')
        self.assertFalse(result['release_qualified'])
        self.cli(packet, True)

    def test_all_row_orders_and_legacy_absolute_paths(self):
        for order in itertools.permutations(BYTES):
            for prefix in [PROXY, '/historical/unavailable/cache/']:
                with self.subTest(order=order, prefix=prefix):
                    packet = self.packet()
                    rows = [{'input': prefix + name, 'sha256': EXPECTED[name]} for name in order]
                    self.reseal(packet, rows)
                    metadata, _ = gaps.inspect_packet(packet, HEAD)
                    self.assertEqual(metadata['head'], HEAD)

    def test_every_cross_file_digest_substitution_in_every_row_order(self):
        for target, donor in itertools.permutations(BYTES, 2):
            for order in itertools.permutations(BYTES):
                with self.subTest(target=target, donor=donor, order=order):
                    packet = self.packet()
                    rows = [{'input': '/legacy/' + name,
                             'sha256': EXPECTED[donor if name == target else name]} for name in order]
                    self.reseal(packet, rows)
                    self.reject(packet, 'dependency mismatch')

    def test_every_digest_permutation_in_every_row_order(self):
        names = tuple(BYTES)
        for donors in itertools.permutations(names):
            if donors == names:
                continue
            substitutions = dict(zip(names, donors))
            for order in itertools.permutations(names):
                with self.subTest(donors=donors, order=order):
                    packet = self.packet()
                    rows = [{'input': PROXY + name, 'sha256': EXPECTED[substitutions[name]]}
                            for name in order]
                    self.reseal(packet, rows)
                    self.reject(packet, 'dependency mismatch')

    def test_each_omission_and_duplicate_basename(self):
        original = gaps.load(self.base / 'dependency-inputs.json')
        for index, name in enumerate(BYTES):
            with self.subTest(omitted=name):
                packet = self.packet()
                self.reseal(packet, original[:index] + original[index + 1:])
                self.reject(packet, 'missing dependency provenance')
            with self.subTest(duplicated=name):
                packet = self.packet()
                rows = copy.deepcopy(original)
                donor = (index + 1) % 3
                rows[index] = {'input': '/different/absolute/path/' + Path(rows[donor]['input']).name,
                               'sha256': rows[donor]['sha256']}
                self.reseal(packet, rows)
                self.reject(packet, 'unexpected or duplicate dependency basename')

    def test_each_changed_file_with_consistent_packet_checksums(self):
        for name in BYTES:
            with self.subTest(name=name):
                packet = self.packet()
                (packet / PROXY / name).write_bytes(BYTES[name] + b'CHANGED\n')
                self.reseal(packet)
                self.reject(packet, 'dependency mismatch')

    def test_each_changed_file_without_resealing(self):
        for name in BYTES:
            with self.subTest(name=name):
                packet = self.packet()
                (packet / PROXY / name).write_bytes(BYTES[name] + b'CHANGED\n')
                with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                    gaps.inspect_packet(packet, HEAD)
                self.cli(packet, False)


if __name__ == '__main__':
    unittest.main()
