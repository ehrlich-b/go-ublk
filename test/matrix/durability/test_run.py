"""Exercise the host receipt/reset boundary with an ordinary fake QEMU process."""
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest

from run import REPO, SOURCE, boot, successful


class ReceiptTests(unittest.TestCase):
    def test_source_is_ancestor_of_integrated_head(self):
        subprocess.run(['git', 'merge-base', '--is-ancestor', SOURCE, 'HEAD'],
                       cwd=REPO, check=True)

    def fixture(self, body, timeout=3):
        temporary = tempfile.TemporaryDirectory(prefix='d-')
        self.addCleanup(temporary.cleanup)
        work = Path(temporary.name)
        (work/'build').mkdir()
        (work/'build/userland.cpio').write_bytes(b'')
        (work/'payload.cpio').write_bytes(b'')
        kernel = work/'kernel'
        kernel.mkdir()
        (kernel/'modules.cpio').write_bytes(b'')
        disk = work/'disk.ext4'
        disk.write_bytes(bytes(4096))
        fake = work/'fake-qemu'
        fake.write_text('#!'+sys.executable+'\n'+'''
import json, os, pathlib, socket, sys, time
serial = sys.argv[sys.argv.index('-serial', sys.argv.index('-serial')+1)+1]
path = serial.removeprefix('unix:').split(',')[0]
console = sys.argv[sys.argv.index('-serial')+1].removeprefix('file:')
folder = pathlib.Path(console).parent
(folder/'qemu.pid').write_text(str(os.getpid()))
s = socket.socket(socket.AF_UNIX)
s.bind(path)
s.listen(1)
conn, _ = s.accept()
conn.settimeout(2)
'''+body)
        fake.chmod(0o755)
        args = SimpleNamespace(qemu=str(fake), matrix_home=work, head='a'*40, timeout=timeout,
                               mem=4096)
        return work, kernel, disk, args

    def test_receipt_saved_before_ack_and_kill(self):
        work, kernel, disk, args = self.fixture('''
conn.sendall(b'{"kind":"meta"}\\n')
assert conn.recv(3) == b'OK\\n'
assert json.loads((folder/'receipts.jsonl').read_text()) == {'kind':'meta'}
conn.sendall(b'{"kind":"armed"}\\n')
time.sleep(10)
''')
        messages, stop = boot(args, kernel, work, 'fake/sync/01', 'write', disk)
        self.assertEqual(messages, [dict(kind='meta'), dict(kind='armed')])
        self.assertEqual(stop['returncode'], -9)
        self.assertLessEqual(stop['durable_receipt_ns'], stop['killed_ns'])
        receipt = work/'fake/sync/01/write/receipts.jsonl'
        self.assertEqual([json.loads(s) for s in receipt.read_text().splitlines()], messages)

    def test_deadline_kills_unresponsive_guest(self):
        work, kernel, disk, args = self.fixture('time.sleep(10)\n', timeout=.3)
        with self.assertRaises((TimeoutError, socket.timeout)):
            boot(args, kernel, work, 'fake/sync/01', 'write', disk)
        pid = int((work/'fake/sync/01/write/qemu.pid').read_text())
        with self.assertRaises(ProcessLookupError):
            os.kill(pid, 0)

    def test_no_controls_cannot_pass(self):
        self.assertFalse(successful(dict(replay=dict(rc=0, result=dict(replay='PASS')),
                                        crash_rc=0, controls={})))


if __name__ == '__main__':
    unittest.main()
