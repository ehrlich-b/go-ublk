"""Device-free tests of receipt completeness and the host boundary."""

import base64
from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

import exercise
import run as guest_run
from receipt import KERNEL, ROWS, serial_logs, serial_receipt, validate_rows
from run import allowed_host, collect_receipt, digest


SCRIPT = Path(__file__).resolve().parent
FIXTURE = SCRIPT.parents[1] / "testdata" / "debian-6.12.115"
CRASH = "sigkill-01"


def write_serial(path, rows, logs, guest_exit):
    archive = io.BytesIO()
    with tarfile.open(fileobj=archive, mode="w:gz") as tar:
        for name, content in logs.items():
            member = tarfile.TarInfo(name)
            member.size = len(content)
            tar.addfile(member, io.BytesIO(content))
    with path.open("w") as serial:
        exercise.emit(serial, "KERNEL", KERNEL)
        for row in rows:
            exercise.emit(serial, "ROW", json.dumps(row))
        exercise.emit(serial, "DATA", base64.b64encode(archive.getvalue()).decode())
        exercise.emit(serial, "EXIT", guest_exit)


class ReceiptRowsTest(unittest.TestCase):
    def setUp(self):
        self.rows = [{"id": row, "status": "PASS"} for row in ROWS]

    def test_accepts_complete_passing_rows(self):
        validate_rows(self.rows, require_pass=True)

    def test_rejects_missing_row(self):
        del self.rows[3]
        with self.assertRaisesRegex(ValueError, "missing"):
            validate_rows(self.rows, require_pass=True)

    def test_rejects_skipped_row(self):
        self.rows[3]["status"] = "SKIP"
        with self.assertRaisesRegex(ValueError, "expected PASS or FAIL"):
            validate_rows(self.rows, require_pass=True)

    def test_rejects_failed_row_for_qualification(self):
        self.rows[3]["status"] = "FAIL"
        validate_rows(self.rows, require_pass=False)
        with self.assertRaisesRegex(ValueError, "FAIL"):
            validate_rows(self.rows, require_pass=True)


class HostBoundaryTest(unittest.TestCase):
    def test_guest_requires_exact_unprivileged_forge2_host(self):
        self.assertTrue(allowed_host("forge2-vm", 1000))
        for host, uid in (("forge", 1000), ("rig", 1000), ("other-forge2-vm", 1000), ("forge2-vm", 0)):
            with self.subTest(host=host, uid=uid):
                self.assertFalse(allowed_host(host, uid))


class ReceiptReplayTest(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.scratch = Path(temporary.name)
        self.output = self.scratch / "receipt"
        self.results = json.loads((FIXTURE / "results.json").read_text())
        self.rows, _, chunks = serial_receipt(FIXTURE / "serial.log")
        self.logs = serial_logs(chunks)

    def check_rejected(self, message):
        result = subprocess.run(
            [sys.executable, "-B", SCRIPT / "check-receipt.py", self.output / "results.json"],
            capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(message, result.stderr)

    def rewrite_passing_receipt(self):
        serial = self.output / "serial.log"
        write_serial(serial, self.rows, self.logs, guest_exit=0)
        self.results.update(rows=self.rows, serial_sha256=digest(serial))
        (self.output / "results.json").write_text(json.dumps(self.results))

    def test_rejects_missing_console(self):
        shutil.copytree(FIXTURE, self.output, ignore=shutil.ignore_patterns("console.log"))
        self.check_rejected("missing console.log")

    def test_rejects_missing_archive_log_even_with_loose_copy(self):
        shutil.copytree(FIXTURE, self.output)
        missing = f"{CRASH}.reap.log"
        del self.logs[missing]
        self.rewrite_passing_receipt()
        self.assertTrue((self.output / missing).is_file())
        self.check_rejected(f"missing {missing} from serial archive")
        with redirect_stdout(io.StringIO()), self.assertRaisesRegex(ValueError, "from serial archive"):
            collect_receipt(self.output, self.results["runtime_commit"], KERNEL, qemu_exit=0)

    def test_rejects_claimed_reap_of_empty_device_set(self):
        shutil.copytree(FIXTURE, self.output)
        self.rows[ROWS.index(CRASH)]["detail"]["devices_after_kill"] = []
        self.rewrite_passing_receipt()
        self.check_rejected("missing ublk nodes before reap")

    def test_interrupted_receipt_retains_completed_failure(self):
        self.output.mkdir()
        for name in ("inputs.json", "ublk-mem.buildinfo"):
            shutil.copyfile(FIXTURE / name, self.output / name)
        self.rows[ROWS.index(CRASH)]["status"] = "FAIL"
        serial = self.output / "serial.log"
        write_serial(serial, self.rows, self.logs, guest_exit=1)
        full = serial.read_text()
        for content, qemu_exit in ((full.split("GO_UBLK_GUEST_DATA=")[0], 1),
                                   (full, None)):
            with self.subTest(qemu_exit=qemu_exit):
                serial.write_text(content)
                with redirect_stdout(io.StringIO()):
                    try:
                        status = collect_receipt(self.output, self.results["runtime_commit"],
                                                 KERNEL, qemu_exit=qemu_exit)
                        self.assertEqual(status, 1)
                    except ValueError:
                        self.assertEqual(qemu_exit, 1)
                results = json.loads((self.output / "results.json").read_text())
                self.assertEqual(results["rows"][ROWS.index(CRASH)]["status"], "FAIL")
                self.assertEqual(results["qemu_exit"], qemu_exit)
                if qemu_exit == 1:
                    self.assertIsNone(results["guest_exit"])

    def test_timeout_collects_complete_serial_receipt(self):
        work = self.scratch / "work"
        output = self.scratch / "timeout"
        packages = self.scratch / "packages"
        self.rows[ROWS.index(CRASH)]["status"] = "FAIL"

        def command(args, **kwargs):
            if args[:2] == ["git", "status"]:
                return ""
            if args[:2] == ["git", "rev-parse"]:
                return self.results["runtime_commit"]
            return "qemu test"

        def build(binary, head):
            binary.write_bytes(b"binary")
            return "build info"

        def launch(args, **kwargs):
            if "timeout" in kwargs:
                write_serial(output / "serial.log", self.rows, self.logs, guest_exit=1)
                raise subprocess.TimeoutExpired(args, kwargs["timeout"])
            (work / "initramfs.cpio.gz").write_bytes(b"initramfs")

        with (patch.object(guest_run, "cmd", side_effect=command),
              patch.object(guest_run, "build_binary", side_effect=build),
              patch.object(guest_run.subprocess, "run", side_effect=launch),
              redirect_stdout(io.StringIO())):
            self.assertEqual(guest_run.run(packages, work, output, {"kernel": KERNEL}), 1)
        results = json.loads((output / "results.json").read_text())
        self.assertIsNone(results["qemu_exit"])
        self.assertEqual(results["rows"][ROWS.index(CRASH)]["status"], "FAIL")

    def test_persists_crash_failure_before_reaper(self):
        guest = self.scratch / "guest"
        guest.mkdir()
        block = "/dev/ublkb0"
        nodes = [block, "/dev/ublkc0"]
        server = Mock(pid=123)
        server.poll.side_effect = [None, -9]
        server.wait.return_value = -9
        server_log = b"server started\n"

        def start_server(name, queues, size, log):
            log.write(server_log)
            return server, block, nodes

        serial = io.StringIO()
        with (
            patch.object(exercise, "EXPORT", guest),
            patch.object(exercise, "devices", return_value=[]),
            patch.object(exercise, "start_server", side_effect=start_server),
            patch.object(exercise.subprocess, "run") as reaper,
        ):
            self.assertFalse(exercise.exercise(CRASH, serial))
            reaper.assert_not_called()
        row = json.loads(serial.getvalue().split("=", 1)[1])
        self.assertEqual(row["status"], "FAIL")
        self.assertEqual(row["detail"]["devices_after_kill"], [])
        self.assertIn("missing ublk nodes before reap", row["detail"]["error"])
        self.rows[ROWS.index(CRASH)] = row
        self.logs[f"{CRASH}.server.log"] = (guest / f"{CRASH}.server.log").read_bytes()
        del self.logs[f"{CRASH}.reap.log"]

        self.output.mkdir()
        for name in ("inputs.json", "ublk-mem.buildinfo", "console.log"):
            shutil.copyfile(FIXTURE / name, self.output / name)
        write_serial(self.output / "serial.log", self.rows, self.logs, guest_exit=1)
        with redirect_stdout(io.StringIO()):
            status = collect_receipt(self.output, self.results["runtime_commit"], KERNEL, qemu_exit=0)
        self.assertEqual(status, 1)
        results = json.loads((self.output / "results.json").read_text())
        self.assertEqual(results["guest_exit"], 1)
        self.assertEqual(results["rows"], self.rows)
        self.assertEqual((self.output / f"{CRASH}.server.log").read_bytes(), server_log)
        self.assertFalse((self.output / f"{CRASH}.reap.log").exists())
