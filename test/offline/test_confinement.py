"""Synthetic packet controls for descriptor confinement; no device execution."""
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from unittest.mock import patch

from test_acceptance import AcceptanceFixture, acceptance


def snapshot(root):
    """Observe fixture bytes and links without following attack links."""
    result = {}
    for parent, directories, files in os.walk(root, followlinks=False):
        for name in directories + files:
            path = Path(parent) / name
            key = str(path.relative_to(root))
            if path.is_symlink():
                result[key] = ["link", os.readlink(path)]
            elif path.is_file():
                result[key] = ["file", hashlib.sha256(path.read_bytes()).hexdigest()]
            else:
                result[key] = ["mode", path.lstat().st_mode]
    return result


class ConfinementTests(AcceptanceFixture):
    def setUp(self):
        super().setUp()
        retained = os.environ.get("OFFLINE_TEST_EVIDENCE")
        if retained:
            self.base = Path(tempfile.mkdtemp(prefix=self._testMethodName + "-", dir=retained))
        self.sequence = 0

    def packet(self):
        self.sequence += 1
        base = self.base / str(self.sequence)
        base.mkdir()
        self.repo, self.output = base / "source", base / "packet"
        self.repo.mkdir()
        code, receipt, _ = self.run_fake()
        self.assertEqual(code, 0)
        self.assertEqual(acceptance.verify(self.output), receipt)
        return base, self.output, receipt

    def reject_unchanged_retry(self, target):
        before = snapshot(self.base)
        with self.assertRaises((ValueError, OSError)):
            acceptance.verify(target)
        cli = subprocess.run([sys.executable, "-B", acceptance.__file__, "--verify", str(target)],
                             capture_output=True, text=True, timeout=5)
        self.assertEqual(cli.returncode, 1, cli.stdout + cli.stderr)
        self.assertTrue(cli.stderr.strip())
        self.assertNotIn("Traceback", cli.stderr)
        self.assertEqual(snapshot(self.base), before)
        self.packet()  # A separate ordinary retry still passes API verification.

    def link_case(self, relative):
        base, output, _ = self.packet()
        target = output / relative
        outside = base / "outside"
        if target.is_dir():
            shutil.copytree(target, outside)
        else:
            shutil.copyfile(target, outside)
        # This rename is the attack fixture, not a repair of any failed packet.
        target.rename(base / "original")
        target.symlink_to(outside, target_is_directory=outside.is_dir())
        self.reject_unchanged_retry(output)

    def test_logs_directory_link(self):
        self.link_case("logs")

    def test_consumer_directory_link(self):
        self.link_case("consumer-inputs")

    def test_handoff_link(self):
        self.link_case("handoff.json")

    def test_artifact_leaf_link(self):
        self.link_case("snapshots/receipt.json")

    def test_evidence_root_link(self):
        base, output, _ = self.packet()
        alias = base / "alias"
        alias.symlink_to(output, target_is_directory=True)
        self.reject_unchanged_retry(alias)

    def test_linked_ancestor_and_output_creation(self):
        base, output, _ = self.packet()
        alias = self.base / "alias"
        alias.symlink_to(base, target_is_directory=True)
        self.reject_unchanged_retry(alias / output.name)
        before = snapshot(self.base)
        with self.assertRaises(OSError):
            acceptance.Acceptance(self.repo, alias / "new", runner=lambda *args: self.fail("executed"))
        result = subprocess.run([sys.executable, "-B", acceptance.__file__, "--output", str(alias / "new")],
                                capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 1)
        self.assertEqual(snapshot(self.base), before)

    def test_cli_relative_parent_path_preserves_version_one_packet(self):
        base, output, receipt = self.packet()
        target = Path("..") / output.name
        result = subprocess.run([sys.executable, "-B", acceptance.__file__, "--verify", str(target)],
                                cwd=self.repo, capture_output=True, text=True, timeout=5)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(acceptance.verify(output), receipt)

    def test_parent_link_cannot_be_hidden_by_dotdot(self):
        base, output, _ = self.packet()
        alias = base / "alias"
        alias.symlink_to(self.repo, target_is_directory=True)
        target = alias / ".." / output.name
        # The link must be rejected before lexical normalization can hide it.
        with self.assertRaises(OSError):
            acceptance.verify(target)
        self.reject_unchanged_retry(target)

    def test_dangling_artifact_link(self):
        base, output, _ = self.packet()
        target = output / "logs/unit.log"
        target.rename(base / "original")
        target.symlink_to(base / "absent")
        self.reject_unchanged_retry(output)

    def test_dangling_work_link_invalidates_cleanup(self):
        base, output, _ = self.packet()
        (output / "work").symlink_to(base / "absent", target_is_directory=True)
        self.reject_unchanged_retry(output)

    def test_regular_replacement_hash_mismatch(self):
        base, output, _ = self.packet()
        replacement = base / "replacement"
        replacement.write_bytes(b"different regular bytes\n")
        replacement.replace(output / "logs/unit.log")
        self.reject_unchanged_retry(output)

    def test_fifo_and_directory_are_rejected_without_blocking(self):
        for relative, kind in [("logs/unit.log", "fifo"), ("handoff.json", "fifo"),
                               ("handoff.json", "directory"), ("source.tar", "directory")]:
            with self.subTest(relative=relative, kind=kind):
                base, output, _ = self.packet()
                target = output / relative
                target.rename(base / "original")
                if kind == "fifo":
                    os.mkfifo(target)
                else:
                    target.mkdir()
                # CLI first: its timeout bounds a regression that blocks on open.
                result = subprocess.run([sys.executable, "-B", acceptance.__file__, "--verify", str(output)],
                                        capture_output=True, text=True, timeout=5)
                self.assertEqual(result.returncode, 1)
                self.reject_unchanged_retry(output)

    def test_leaf_swap_after_fstat_reads_only_pinned_original(self):
        base, output, receipt = self.packet()
        victim = output / "logs/source-sha.log"
        inode = victim.stat().st_ino
        outside = base / "outside"
        sentinel = b"OUTSIDE MUST NEVER BE CONSUMED\n"
        outside.write_bytes(sentinel)
        fstat = acceptance.os.fstat
        fired = []
        def swap(fd):
            observed = fstat(fd)
            if observed.st_ino == inode and not fired:
                fired.append(True)
                victim.rename(base / "original")
                victim.symlink_to(outside)
            return observed
        read = acceptance.Evidence.read
        consumed = []
        def observe(evidence, relative):
            data = read(evidence, relative)
            consumed.append(data)
            return data
        with patch.object(acceptance.os, "fstat", side_effect=swap), \
                patch.object(acceptance.Evidence, "read", new=observe):
            self.assertEqual(acceptance.verify(output), receipt)
        self.assertTrue(fired)
        self.assertNotIn(sentinel, consumed)
        self.assertIn(b"a" * 40 + b"\n", consumed)
        self.assertEqual(outside.read_bytes(), sentinel)
        self.reject_unchanged_retry(output)

    def test_directory_swap_after_open_uses_pinned_original(self):
        base, output, receipt = self.packet()
        outside = base / "outside"
        shutil.copytree(output / "logs", outside)
        sentinel = b"OUTSIDE DIRECTORY MUST NEVER BE CONSUMED\n"
        (outside / "source-sha.log").write_bytes(sentinel)
        directory = acceptance.Evidence._directory
        fired = []
        def swap(evidence, name, parent=None):
            fd = directory(evidence, name, parent)
            if name == "logs" and not fired:
                fired.append(True)
                (output / "logs").rename(base / "original")
                (output / "logs").symlink_to(outside, target_is_directory=True)
            return fd
        with patch.object(acceptance.Evidence, "_directory", new=swap):
            self.assertEqual(acceptance.verify(output), receipt)
        self.assertTrue(fired)
        self.assertEqual((outside / "source-sha.log").read_bytes(), sentinel)
        self.reject_unchanged_retry(output)

    def test_provenance_parses_the_hashed_bytes_without_reopening(self):
        base, output, receipt = self.packet()
        original_read = acceptance.Evidence.read
        counts = {}
        def replace_after_read(evidence, relative):
            data = original_read(evidence, relative)
            counts[relative] = counts.get(relative, 0) + 1
            if relative == "logs/source-sha.log":
                replacement = base / "replacement"
                replacement.write_bytes(b"b" * 40 + b"\n")
                replacement.replace(output / relative)
            return data
        with patch.object(acceptance.Evidence, "read", new=replace_after_read):
            self.assertEqual(acceptance.verify(output), receipt)
        self.assertEqual(counts["logs/source-sha.log"], 1)
        self.reject_unchanged_retry(output)

    def test_record_rejects_links_and_retains_parsed_bytes(self):
        base = self.base / "record"
        base.mkdir()
        output = base / "packet"
        session = acceptance.Acceptance(base, output)
        outside = base / "outside"
        outside.write_bytes(b"outside sentinel")
        (output / "logs/source-sha.log").symlink_to(outside)
        before = snapshot(base)
        with self.assertRaises((ValueError, OSError)):
            session.record("logs/source-sha.log")
        self.assertEqual(snapshot(base), before)
        (output / "logs").rename(base / "original")
        (output / "logs").symlink_to(base / "original", target_is_directory=True)
        with self.assertRaises((ValueError, OSError)):
            session.record("logs/source-sha.log")
        self.packet()
        # after_step parses retained bytes even if a regular name is replaced.
        fresh = acceptance.Acceptance(base, base / "fresh")
        path = fresh.output / "logs/source-sha.log"
        path.write_bytes(b"a" * 40 + b"\n")
        fresh.record("logs/source-sha.log")
        path.write_bytes(b"b" * 40 + b"\n")
        fresh.after_step({"id": "source-sha", "log": "logs/source-sha.log"})
        self.assertEqual(fresh.receipt["source_sha"], "a" * 40)
