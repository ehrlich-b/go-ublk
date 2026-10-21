"""Device-free checks for archive determinism and qualification boundaries."""
import importlib.util
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('adapter', Path(__file__).with_name('dl-ublk.py'))
adapter = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adapter)


class AdapterTest(unittest.TestCase):
    def test_archive_is_reproducible_and_preserves_mode(self):
        files = [('binary', b'payload', 0o755), ('source', b'data', 0o644)]
        first = adapter.tar_bytes(files)
        self.assertEqual(first, adapter.tar_bytes(list(reversed(files))))
        with adapter.tarfile.open(fileobj=io.BytesIO(first)) as archive:
            self.assertEqual(archive.getmember('binary').mode, 0o755)
            self.assertEqual(archive.getmember('source').mtime, 0)
            self.assertEqual(archive.extractfile('binary').read(), b'payload')

    def test_proxy_environment_has_no_public_fallback_or_inherited_bypass(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.dict(adapter.os.environ, {'GOPROXY': 'https://github.com,direct',
                                                'GOPRIVATE': '*', 'GONOPROXY': '*'}):
                env = adapter.environment(root / 'cache', root / 'proxy')
            self.assertEqual(env['GOPROXY'], (root / 'proxy').as_uri())
            self.assertEqual(env['GONOPROXY'], 'none')
            self.assertEqual(env['GOPRIVATE'], '')
            self.assertEqual(env['GOTOOLCHAIN'], 'local')
            self.assertEqual(env['GOVCS'], '*:off')
            self.assertFalse(list((root / 'cache/modcache').iterdir()))
            with self.assertRaises(FileExistsError):
                adapter.environment(root / 'cache', root / 'proxy')

    def test_output_cannot_be_inside_source(self):
        with self.assertRaises(ValueError):
            adapter.outside(adapter.ROOT / 'build/packet')

    def test_digest_and_sha_validation_reject_tampering(self):
        with tempfile.TemporaryDirectory() as tmp:
            packet = Path(tmp)
            core = packet / 'core'
            core.write_bytes(b'fake-toolchain')
            data = {'head': 'frozen', 'core': str(core), 'core_sha256': adapter.digest(core),
                    'rehearsal': 'pass-local-only', 'blockers': adapter.BLOCKERS}
            adapter.write_json(packet / 'packet.json', data)
            adapter.seal(packet)
            with patch.object(adapter, 'clean_head', return_value='frozen'):
                self.assertEqual(adapter.verify(packet), data)
                core.write_bytes(b'changed-toolchain')
                with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                    adapter.verify(packet)
            with patch.object(adapter, 'clean_head', return_value='other'):
                with self.assertRaisesRegex(ValueError, 'committed HEAD'):
                    adapter.verify(packet)

    def test_qualification_fails_for_a_valid_local_rehearsal(self):
        with patch.object(adapter, 'verify', return_value={'qualification': 'blocked'}):
            with patch('sys.argv', ['dl-ublk.py', 'qualify', '--packet', '/unused']):
                with self.assertRaisesRegex(ValueError, 'qualification blocked'):
                    adapter.main()


if __name__ == '__main__':
    unittest.main()
