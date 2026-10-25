"""Synthetic format controls only; no test here supplies live qualification."""
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest

import qualification_gaps as gaps
from qualification_file_fixture import file_payload

spec = importlib.util.spec_from_file_location('adapter', Path(__file__).with_name('dl-ublk.py'))
adapter = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adapter)
HEAD = '1' * 40


def write(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, sort_keys=True) + '\n')


def ref(path, packet):
    return {'path': path.relative_to(packet).as_posix(), 'sha256': gaps.digest(path)}


def fixture(packet):
    packet.mkdir()
    for name in gaps.POLICY:
        path = packet / 'context' / name
        path.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(gaps.ROOT / name, path)
    for name in ['SUPPORT.md', 'PACKET.md', 'logs/artifacts.log', 'logs/consumer.log', 'consumer/go.mod']:
        path = packet / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('SYNTHETIC FORMAT CONTROL ONLY\n')
    metadata = {'head': HEAD, 'core_sha256': '2' * 64, 'blockers': adapter.BLOCKERS,
                'rehearsal': 'pass-local-only'}
    write(packet / 'packet.json', metadata)
    write(packet / 'historical-support.json', {
        'candidate': HEAD, 'runs': gaps.load(gaps.ROOT / 'test/matrix/results/matrix.json')['runs'],
        'runs_detail': gaps.load(gaps.ROOT / 'test/matrix/results/runs-detail.json')})
    with tarfile.open(packet / 'source.tar.gz', 'w:gz') as tar:
        member = tarfile.TarInfo('go-ublk-' + HEAD + '/control.txt')
        member.size = 7
        tar.addfile(member, io.BytesIO(b'control'))
    (packet / 'linux-amd64.tar.gz').write_bytes(b'synthetic binary archive')
    deps = []
    for suffix in ['mod', 'info', 'zip']:
        path = packet / 'proxy/golang.org/x/sys/@v' / ('v0.28.0.' + suffix)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(('SYNTHETIC DEPENDENCY ' + suffix.upper() + '\n').encode('ascii'))
        deps.append({'input': '/unavailable/' + path.name, 'sha256': gaps.digest(path)})
    write(packet / 'dependency-inputs.json', deps)
    write(packet / 'consumer-environment.json', {
        'GOPROXY': 'file:///unavailable/proxy', 'GOVCS': '*:off', 'GOTOOLCHAIN': 'local',
        'GONOPROXY': 'none', 'GOPRIVATE': '', 'GOENV': 'off', 'GOWORK': 'off',
        'GOSUMDB': 'off', 'GONOSUMDB': 'none'})
    adapter.seal(packet)
    _, identities = gaps.inspect_packet(packet, HEAD)
    for kind in ['kernel', 'image', 'corpus']:
        (packet / kind).write_text('SYNTHETIC ' + kind)

    def record(name, kernel_id=None):
        payload = {kind + '_sha256': gaps.digest(packet / kind) for kind in ['kernel', 'image', 'corpus']}
        payload.update(release_check_exit=0, skips_retained=True, systemd=True, mounted_filesystem=True,
                       verifying_writer=True, crash=True, upgrade=True, io_errors=0,
                       measured=True, raw_samples=[1, 2, 3], route='owned', public_fallback=False,
                       tls=True, authentication=True, routing=True, retention=True, separate_host=True,
                       trust=True, reset_before_delivery=True, all_tests_pass=True, id=kernel_id)
        if name == 'pm-go-ublk-file-durability':
            payload = {kind + '_sha256': payload[kind + '_sha256']
                       for kind in ['kernel', 'image', 'corpus']}
            payload.update(file_payload(packet, identities))
        evidence = packet / 'records' / (name + '.json')
        write(evidence, payload)
        acceptance = packet / 'records' / (name + '-acceptance.json')
        write(acceptance, {'accepted_by': 'SYNTHETIC FORMAT CONTROL ONLY', 'identities': identities,
                           'evidence_sha256': gaps.digest(evidence)})
        return {'identities': identities.copy(), 'status': 'accepted', 'provenance': 'measured',
                'synthetic': False, 'evidence': ref(evidence, packet), 'acceptance': ref(acceptance, packet),
                **{kind: ref(packet / kind, packet) for kind in ['kernel', 'image', 'corpus']}}

    records = {key: record(key) for key in gaps.OBLIGATIONS}
    matrix = [dict(record('row-' + key, key), id=key) for key in gaps.required_matrix()]
    for key in ['A1', 'pm-go-ublk-kernel-acceptance']:
        records[key]['matrix'] = copy.deepcopy(matrix)
    write(packet / 'qualification-evidence.json', {'final_sha': HEAD, 'obligations': records})


class QualificationGapsTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(tempfile.mkdtemp(prefix='qualification-controls-'))
        cls.base = cls.root / 'format-only'
        fixture(cls.base)
        print('Retained synthetic control fixtures:', cls.root, flush=True)

    def setUp(self):
        self.packet = self.root / self._testMethodName
        shutil.copytree(self.base, self.packet)
        self.claims = gaps.load(self.packet / 'qualification-evidence.json')

    def report(self):
        write(self.packet / 'qualification-evidence.json', self.claims)
        report = gaps.evaluate(self.packet, HEAD)
        write(self.packet.parent / (self._testMethodName + '-result.json'), report)
        self.assertEqual(report['status'], 'HOLD')
        self.assertFalse(report['release_qualified'])
        self.assertEqual({r['id'] for r in report['obligations']}, set(gaps.OBLIGATIONS))
        return report

    def rejected(self, needle):
        result = self.report()
        self.assertFalse(result['format_valid'])
        self.assertIn(needle, json.dumps(result))

    def test_complete_format_control_cannot_authorize_release(self):
        self.assertTrue(self.report()['format_valid'])

    def test_missing_row(self):
        del self.claims['obligations']['A1']
        self.rejected('missing/unknown obligation row')

    def test_changed_final_sha(self):
        self.claims['final_sha'] = '3' * 40
        self.rejected('changed final SHA')

    def test_stale_packet(self):
        result = gaps.evaluate(self.packet, '4' * 40)
        self.assertFalse(result['format_valid'])
        self.assertIn('stale packet', json.dumps(result))

    def test_missing_distro_and_kernel(self):
        for key in ['A1', 'pm-go-ublk-kernel-acceptance']:
            rows = self.claims['obligations'][key]['matrix']
            self.claims['obligations'][key]['matrix'] = [r for r in rows if r['id'].startswith('mainline-')][:6]
        self.rejected('missing distro/kernel rows')

    def test_missing_mainline_kernel(self):
        self.claims['obligations']['A1']['matrix'].pop()
        self.rejected('missing distro/kernel rows')

    def test_mismatched_dependency(self):
        self.claims['obligations']['A2']['identities']['dependency_sha256'] = '5' * 64
        self.rejected('dependency/toolchain identity mismatch')

    def test_mismatched_toolchain(self):
        self.claims['obligations']['dl-core']['identities']['toolchain_sha256'] = '6' * 64
        self.rejected('dependency/toolchain identity mismatch')

    def test_mismatched_source(self):
        self.claims['obligations']['A2']['identities']['source_sha256'] = '7' * 64
        self.rejected('source/binary/dependency/toolchain identity mismatch')

    def test_mismatched_binary(self):
        self.claims['obligations']['A1']['identities']['binary_sha256'] = '8' * 64
        self.rejected('source/binary/dependency/toolchain identity mismatch')

    def test_fabricated_benchmark(self):
        self.claims['obligations']['benchmark']['provenance'] = 'fabricated'
        self.rejected('fabricated provenance')

    def test_unaccepted_lifecycle(self):
        self.claims['obligations']['lifecycle']['status'] = 'pending'
        self.rejected('unaccepted evidence')

    def test_synthetic_provenance(self):
        self.claims['obligations']['A1']['synthetic'] = True
        self.rejected('synthetic or fabricated provenance')

    def test_public_fallback(self):
        for proxy in ['https://github.com,direct', 'file:///cache,https://proxy.golang.org', 'file:///cache|direct']:
            env = gaps.load(self.packet / 'consumer-environment.json')
            env['GOPROXY'] = proxy
            self.assertFalse(gaps.safe_environment(env))
        self.claims['obligations']['A3']['status'] = 'local-install-pass'
        self.rejected('unaccepted evidence')

    def test_public_sumdb_and_vcs_bypass(self):
        original = gaps.load(self.packet / 'consumer-environment.json')
        for key, value in [('GOSUMDB', 'sum.golang.org'), ('GOVCS', '*:all'),
                           ('GONOPROXY', '*'), ('GOTOOLCHAIN', 'auto'), ('GOWORK', '/tmp/work')]:
            env = dict(original, **{key: value})
            self.assertFalse(gaps.safe_environment(env), key)

    def test_missing_checksum_row(self):
        path = self.packet / 'SHA256SUMS'
        path.write_text('\n'.join(line for line in path.read_text().splitlines()
                                  if not line.endswith('  source.tar.gz')) + '\n')
        self.rejected('missing checksum row')

    def test_tampered_dependency_bytes(self):
        (self.packet / 'proxy/golang.org/x/sys/@v/v0.28.0.zip').write_bytes(b'corrupt dependency')
        self.rejected('checksum mismatch')

    def test_duplicate_json_claims(self):
        path = self.packet / 'packet.json'
        path.write_text('{"head":"a","head":"b"}')
        self.rejected('duplicate JSON key')

    def test_public_endpoint_claim(self):
        self.change_payload('dl-deps', public_fallback=True)
        self.rejected('public fallback cannot qualify')

    def test_local_install_is_not_owned_endpoint(self):
        self.change_payload('A3', route='local-file')
        self.rejected('local rehearsal/public fallback')

    def test_missing_raw_benchmark_samples(self):
        self.change_payload('benchmark', raw_samples=[])
        self.rejected('fabricated benchmark or missing raw samples')

    def test_missing_lifecycle_verifying_writer(self):
        self.change_payload('lifecycle', verifying_writer=False)
        self.rejected('unaccepted lifecycle packet')

    def test_mismatched_image_identity(self):
        self.change_payload('A1', image_sha256='0' * 64)
        self.rejected('image identity mismatch')

    def test_mismatched_kernel_identity(self):
        self.change_payload('A1', kernel_sha256='0' * 64)
        self.rejected('kernel identity mismatch')

    def test_mismatched_corpus_identity(self):
        self.change_payload('benchmark', corpus_sha256='0' * 64)
        self.rejected('corpus identity mismatch')

    def test_missing_reset(self):
        self.change_payload('reset', reset_before_delivery=False)
        self.rejected('missing reset sequence')

    def test_evidence_path_escape(self):
        self.claims['obligations']['A1']['evidence']['path'] = '../outside'
        self.rejected('packet')

    def change_payload(self, key, **changes):
        record = self.claims['obligations'][key]
        path = self.packet / record['evidence']['path']
        payload = gaps.load(path)
        payload.update(changes)
        write(path, payload)
        record['evidence'] = ref(path, self.packet)
        acceptance = self.packet / record['acceptance']['path']
        accepted = gaps.load(acceptance)
        accepted['evidence_sha256'] = gaps.digest(path)
        write(acceptance, accepted)
        record['acceptance'] = ref(acceptance, self.packet)

    def test_cli_writes_hold_and_refuses_overwrite(self):
        output = self.packet.parent / 'cli-hold.json'
        argv = ['python3', str(Path(gaps.__file__)), '--packet', str(self.packet),
                '--out', str(output), '--offline', '--expected-head', HEAD]
        result = subprocess.run(argv, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertEqual(gaps.load(output)['status'], 'HOLD')
        self.assertTrue(gaps.load(output)['format_valid'])
        before = gaps.digest(output)
        self.assertNotEqual(subprocess.run(argv, capture_output=True).returncode, 0)
        self.assertEqual(gaps.digest(output), before)


if __name__ == '__main__':
    unittest.main()
