"""Deterministic write attacks with fake runners; no product subprocesses."""
import contextlib
import io
import os
from pathlib import Path
import tempfile
import time
from unittest.mock import patch

from test_acceptance import AcceptanceFixture, FakeRunner, acceptance


class WriteConfinementTests(AcceptanceFixture):
    def setUp(self):
        super().setUp()
        retained = os.environ.get("OFFLINE_TEST_EVIDENCE")
        if retained:
            Path(retained).mkdir(parents=True, exist_ok=True)
            self.base = Path(tempfile.mkdtemp(prefix=self._testMethodName + "-", dir=retained))
            self.repo, self.output = self.base / "repo", self.base / "packet"
            self.repo.mkdir()
        self.marker = self.base / "outside-marker"
        self.marker.write_bytes(b"OUTSIDE MUST STAY UNCHANGED\n")
        self.original = self.marker.read_bytes()
        self.fake = FakeRunner()

    def session(self):
        return acceptance.Acceptance(self.repo, self.output, runner=self.fake)

    def reject(self, session):
        started = time.monotonic()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(session.run(), 1)
        self.assertLess(time.monotonic() - started, 3)
        self.assertEqual(self.marker.read_bytes(), self.original)
        self.assertEqual(self.fake.commands, [])
        self.assertEqual(session.receipt["offline_status"], "FAILED")
        self.assertFalse(session.receipt["release_complete"])
        with self.assertRaises((OSError, ValueError)):
            acceptance.verify(self.output)
        self.retry()

    def retry(self):
        retry = self.base / "ordinary-retry"
        session = acceptance.Acceptance(self.repo, retry, runner=FakeRunner())
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(session.run(), 0)
        self.assertEqual(acceptance.verify(retry), session.receipt)
        self.assertEqual(session.receipt["version"], 1)
        self.assertTrue(all(g["status"] == "NOT_RUN" for g in session.receipt["live_gates"]))
        self.assertEqual(self.marker.read_bytes(), self.original)

    def leaf(self, relative, kind):
        session = self.session()
        target = self.output / relative
        if target.exists():
            target.rename(self.base / "original-receipt")  # Construct the attack.
        if kind == "link":
            target.symlink_to(self.marker)
        elif kind == "hardlink":
            os.link(self.marker, target)
        elif kind == "fifo":
            os.mkfifo(target)
        elif kind == "directory":
            target.mkdir()
        else:
            target.write_bytes(b"unexpected existing file\n")
        self.reject(session)

    def test_linked_log_leaf(self):
        self.leaf("logs/source-sha.log", "link")

    def test_linked_temporary_leaf(self):
        self.leaf("handoff.json.tmp", "link")

    def test_linked_receipt_leaf(self):
        self.leaf("handoff.json", "link")

    def test_hardlinked_log_leaf(self):
        self.leaf("logs/source-sha.log", "hardlink")

    def test_hardlinked_temporary_leaf(self):
        self.leaf("handoff.json.tmp", "hardlink")

    def test_hardlinked_receipt_leaf(self):
        self.leaf("handoff.json", "hardlink")

    def test_fifo_log_leaf(self):
        self.leaf("logs/source-sha.log", "fifo")

    def test_fifo_temporary_leaf(self):
        self.leaf("handoff.json.tmp", "fifo")

    def test_fifo_receipt_leaf(self):
        self.leaf("handoff.json", "fifo")

    def test_existing_log_file(self):
        self.leaf("logs/source-sha.log", "file")

    def test_existing_temporary_file(self):
        self.leaf("handoff.json.tmp", "file")

    def test_replaced_regular_receipt(self):
        self.leaf("handoff.json", "file")

    def test_directory_log_leaf(self):
        self.leaf("logs/source-sha.log", "directory")

    def test_directory_temporary_leaf(self):
        self.leaf("handoff.json.tmp", "directory")

    def test_directory_receipt_leaf(self):
        self.leaf("handoff.json", "directory")

    def test_linked_logs_directory(self):
        session = self.session()
        (self.output / "logs").rename(self.base / "original-logs")
        (self.output / "logs").symlink_to(self.base, target_is_directory=True)
        self.reject(session)
        self.assertFalse((self.base / "source-sha.log").exists())

    def test_replaced_logs_directory(self):
        session = self.session()
        (self.output / "logs").rename(self.base / "original-logs")
        (self.output / "logs").mkdir()
        self.reject(session)
        self.assertEqual(list((self.output / "logs").iterdir()), [])

    def test_linked_parent_refused_before_creation(self):
        linked = self.base / "linked"
        linked.symlink_to(self.base, target_is_directory=True)
        with self.assertRaises(OSError):
            acceptance.Acceptance(self.repo, linked / "new-packet", runner=self.fake)
        self.assertFalse((self.base / "new-packet").exists())
        self.assertEqual(self.fake.commands, [])
        self.retry()

    def test_parent_rename_replacement_during_output_creation(self):
        parent = self.base / "parent"
        parent.mkdir()
        self.output = parent / "packet"
        mkdir = acceptance.os.mkdir
        fired = []
        def swap(name, *args, **kwargs):
            if name == "packet" and not fired:
                fired.append(True)
                parent.rename(self.base / "pinned-parent")
                parent.symlink_to(self.base, target_is_directory=True)
            return mkdir(name, *args, **kwargs)
        with patch.object(acceptance.os, "mkdir", side_effect=swap):
            with self.assertRaises(OSError):
                self.session()
        self.assertTrue(fired)
        self.assertFalse((self.base / "packet").exists())
        self.assertEqual(self.fake.commands, [])
        self.retry()

    def test_logs_swap_during_directory_creation(self):
        directory = acceptance.Evidence._directory
        fired = []
        def swap(evidence, name, parent=None):
            fd = directory(evidence, name, parent)
            if name == "logs" and not fired:
                fired.append(True)
                (self.output / "logs").rename(self.base / "pinned-logs")
                (self.output / "logs").symlink_to(self.base, target_is_directory=True)
            return fd
        with patch.object(acceptance.Evidence, "_directory", new=swap):
            with self.assertRaises(OSError):
                self.session()
        self.assertTrue(fired)
        self.assertEqual(self.fake.commands, [])
        self.assertFalse((self.base / "work").exists())
        self.retry()

    def test_output_root_rename_replacement(self):
        session = self.session()
        self.output.rename(self.base / "pinned-packet")
        self.output.symlink_to(self.base, target_is_directory=True)
        self.reject(session)
        self.assertFalse((self.base / "handoff.json").exists())

    def swap_after_open(self, relative, directory=False, alias=False):
        session = self.session()
        original_open = acceptance.os.open
        fired = []
        def swap(name, flags, *args, **kwargs):
            fd = original_open(name, flags, *args, **kwargs)
            if name == Path(relative).name and flags & os.O_CREAT and not fired:
                fired.append(True)
                if directory:
                    (self.output / "logs").rename(self.base / "pinned-logs")
                    (self.output / "logs").symlink_to(self.base, target_is_directory=True)
                elif alias:
                    os.link(self.output / relative, self.base / "outside-alias")
                else:
                    (self.output / relative).rename(self.base / "pinned-leaf")
                    (self.output / relative).symlink_to(self.marker)
            return fd
        with patch.object(acceptance.os, "open", side_effect=swap):
            self.reject(session)
        self.assertTrue(fired)

    def test_log_leaf_swap_after_exclusive_open(self):
        self.swap_after_open("logs/source-sha.log")

    def test_logs_directory_swap_after_exclusive_open(self):
        self.swap_after_open("logs/source-sha.log", directory=True)

    def test_log_alias_added_after_exclusive_open(self):
        self.swap_after_open("logs/source-sha.log", alias=True)
        self.assertEqual((self.base / "outside-alias").read_bytes(), b"")

    def test_temporary_swap_after_exclusive_open(self):
        self.swap_after_open("handoff.json.tmp")

    def test_receipt_swap_after_temporary_write(self):
        session = self.session()
        check = acceptance.Evidence._check_file
        fired = []
        def swap(evidence, relative, fd):
            check(evidence, relative, fd)
            if relative == "handoff.json.tmp" and os.fstat(fd).st_size and not fired:
                fired.append(True)
                (self.output / "handoff.json").rename(self.base / "original-receipt")
                (self.output / "handoff.json").symlink_to(self.marker)
        with patch.object(acceptance.Evidence, "_check_file", new=swap):
            self.reject(session)
        self.assertTrue(fired)

    def test_parent_swap_at_descriptor_relative_publication(self):
        session = self.session()
        replace = acceptance.os.replace
        fired = []
        def swap(source, target, **kwargs):
            if not fired:
                fired.append(True)
                self.output.rename(self.base / "pinned-packet")
                self.output.symlink_to(self.base, target_is_directory=True)
            return replace(source, target, **kwargs)
        with patch.object(acceptance.os, "replace", side_effect=swap):
            self.reject(session)
        self.assertTrue(fired)
        self.assertFalse((self.base / "handoff.json").exists())
