"""Retained input destination attacks: controlled runners and deterministic swaps."""
import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import tempfile
import time
from unittest.mock import patch

from test_acceptance import AcceptanceFixture, FakeRunner, acceptance


NAMES = ("main.go", "go.mod", "go.sum")


class ConsumerWriteTests(AcceptanceFixture):
    def setUp(self):
        super().setUp()
        retained = os.environ.get("OFFLINE_TEST_EVIDENCE")
        if retained:
            Path(retained).mkdir(parents=True, exist_ok=True)
            self.base = Path(tempfile.mkdtemp(prefix=self._testMethodName + "-", dir=retained))
            self.repo, self.output = self.base / "repo", self.base / "packet"
            self.repo.mkdir()
        self.outside = self.base / "outside"
        self.outside.mkdir()
        self.original = {name: ("OUTSIDE SENTINEL " + name + "\n").encode() for name in NAMES}
        for name, data in self.original.items():
            (self.outside / name).write_bytes(data)
        self.fake = FakeRunner()
        self.session = acceptance.Acceptance(self.repo, self.output, runner=self.fake)
        self.target = self.output / "consumer-inputs"

    def retry(self):
        output = self.base / "ordinary-retry"
        session = acceptance.Acceptance(self.repo, output, runner=FakeRunner())
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(session.run(), 0)
        self.assertEqual(acceptance.verify(output), session.receipt)
        self.assertEqual(session.receipt["version"], 1)
        self.assertEqual(session.receipt["source_sha"], "a" * 40)
        self.assertFalse(session.receipt["release_complete"])
        self.assertTrue(all(g["status"] == "NOT_RUN" for g in session.receipt["live_gates"]))
        self.assertFalse((output / "work").exists())
        source = output / "work/source"
        expected = {
            "main.go": b"fake fixture\n", "go.sum": b"fake fixture\n",
            "go.mod": ("module offline-consumer\n\ngo 1.25\n\n"
                       "require github.com/ehrlich-b/go-ublk v0.0.0\n\n"
                       f"replace github.com/ehrlich-b/go-ublk => {json.dumps(str(source))}\n").encode()}
        for name, data in expected.items():
            self.assertEqual((output / "consumer-inputs" / name).read_bytes(), data)
            self.assertEqual(session.receipt["artifacts"]["consumer-inputs/" + name],
                             hashlib.sha256(data).hexdigest())

    def reject(self):
        start = time.monotonic()
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()) as err:
            code = self.session.run()
        (self.base / "stdout.log").write_text(out.getvalue())
        (self.base / "stderr.log").write_text(err.getvalue())
        # First assertion is deliberately the overwrite oracle for old-loop controls.
        for name, data in self.original.items():
            self.assertEqual((self.outside / name).read_bytes(), data, "outside sentinel changed: " + name)
        self.assertFalse((self.outside / "absent").exists())
        self.assertLess(time.monotonic() - start, 3)
        self.assertEqual(code, 1)
        self.assertEqual([c[0] for c in self.fake.commands],
                         ["source-sha", "source-clean", "source-archive"])
        self.assertEqual(self.session.receipt["offline_status"], "FAILED")
        self.assertFalse(self.session.receipt["release_complete"])
        self.assertTrue(all(s["status"] == "NOT_RUN" for s in self.session.receipt["steps"][3:]))
        self.assertFalse((self.output / "work").exists())
        with self.assertRaises((ValueError, OSError)):
            acceptance.verify(self.output)
        self.retry()

    def test_directory_symlink_overwrite(self):
        self.target.symlink_to(self.outside, target_is_directory=True)
        self.reject()

    def test_preexisting_directory(self):
        self.target.mkdir()
        self.reject()
        self.assertEqual(list(self.target.iterdir()), [])

    def test_fifo_directory_leaf(self):
        os.mkfifo(self.target)
        self.reject()

    def test_regular_directory_leaf(self):
        self.target.write_bytes(b"UNEXPECTED DIRECTORY LEAF\n")
        self.reject()
        self.assertEqual(self.target.read_bytes(), b"UNEXPECTED DIRECTORY LEAF\n")

    def test_dangling_directory_symlink(self):
        self.target.symlink_to(self.outside / "absent", target_is_directory=True)
        self.reject()

    def leaf(self, name, kind):
        mkdir = acceptance.os.mkdir
        fired = []
        def plant(path, *args, **kwargs):
            result = mkdir(path, *args, **kwargs)
            if Path(path).name == "consumer-inputs" and not fired:
                fired.append(True)
                target = self.target / name
                if kind == "symlink":
                    target.symlink_to(self.outside / name)
                elif kind == "hardlink":
                    os.link(self.outside / name, target)
                elif kind == "dangling":
                    target.symlink_to(self.outside / "absent")
                elif kind == "fifo":
                    os.mkfifo(target)
                elif kind == "directory":
                    target.mkdir()
                else:
                    target.write_bytes(b"UNEXPECTED ORDINARY FILE\n")
            return result
        with patch.object(acceptance.os, "mkdir", side_effect=plant):
            self.reject()
        self.assertTrue(fired)
        if kind == "file":
            self.assertEqual((self.target / name).read_bytes(), b"UNEXPECTED ORDINARY FILE\n")

    def directory_swap(self, timing, replacement):
        directory = acceptance.Evidence._directory
        fired = []
        def swap(evidence, name, parent=None):
            selected = name == "consumer-inputs" and not fired
            if not selected:
                return directory(evidence, name, parent)
            if timing == "after_open":
                fd = directory(evidence, name, parent)
            fired.append(True)
            self.target.rename(self.base / "pinned-inputs")  # Attack fixture only.
            if replacement == "symlink":
                self.target.symlink_to(self.outside, target_is_directory=True)
            else:
                self.target.mkdir()
            return fd if timing == "after_open" else directory(evidence, name, parent)
        with patch.object(acceptance.Evidence, "_directory", new=swap):
            self.reject()
        self.assertTrue(fired)
        self.assertEqual(list((self.base / "pinned-inputs").iterdir()), [])
        if replacement == "directory":
            self.assertEqual(list(self.target.iterdir()), [])

    def after_open(self, kind):
        original_open = acceptance.os.open
        fired = []
        def swap(name, flags, *args, **kwargs):
            fd = original_open(name, flags, *args, **kwargs)
            if name == "main.go" and flags & os.O_CREAT and not fired:
                fired.append(True)
                target = self.target / "main.go"
                if kind == "alias":
                    os.link(target, self.outside / "new-alias")
                elif kind == "directory":
                    self.target.rename(self.base / "pinned-inputs")
                    self.target.symlink_to(self.outside, target_is_directory=True)
                else:
                    target.rename(self.base / "pinned-main.go")
                    if kind == "file":
                        target.write_bytes(b"REPLACED FILE\n")
                    else:
                        target.symlink_to(self.outside / "main.go")
            return fd
        with patch.object(acceptance.os, "open", side_effect=swap):
            self.reject()
        self.assertTrue(fired)
        if kind == "alias":
            self.assertEqual((self.outside / "new-alias").read_bytes(), b"")
        if kind in ("leaf", "file"):
            self.assertEqual((self.base / "pinned-main.go").read_bytes(), b"")

    def test_leaf_swap_after_open(self):
        self.after_open("leaf")

    def test_regular_leaf_swap_after_open(self):
        self.after_open("file")
        self.assertEqual((self.target / "main.go").read_bytes(), b"REPLACED FILE\n")

    def test_directory_swap_after_file_open(self):
        self.after_open("directory")

    def test_alias_added_after_file_open(self):
        self.after_open("alias")

    def test_swap_after_write_before_hash(self):
        check = acceptance.Evidence._check_file
        fired = []
        def swap(evidence, relative, fd):
            if relative == "consumer-inputs/main.go" and os.fstat(fd).st_size and not fired:
                fired.append(True)
                (self.target / "main.go").rename(self.base / "retained-main.go")
                (self.target / "main.go").symlink_to(self.outside / "main.go")
            return check(evidence, relative, fd)
        with patch.object(acceptance.Evidence, "_check_file", new=swap):
            self.reject()
        self.assertTrue(fired)
        self.assertEqual((self.base / "retained-main.go").read_bytes(), b"fake fixture\n")
        self.assertNotIn("consumer-inputs/main.go", self.session.receipt["artifacts"])

    def test_ordinary_retained_bytes_and_hashes(self):
        self.session.evidence.close()
        self.retry()


# Each combination is an independent, named unittest (including FIFO with no writer).
for _name in NAMES:
    for _kind in ("symlink", "hardlink", "dangling", "fifo", "directory", "file"):
        def test(self, name=_name, kind=_kind):
            self.leaf(name, kind)
        setattr(ConsumerWriteTests, "test_" + _kind + "_" + _name.replace(".", "_"), test)
for _timing in ("before_open", "after_open"):
    for _replacement in ("symlink", "directory"):
        def test(self, timing=_timing, replacement=_replacement):
            self.directory_swap(timing, replacement)
        setattr(ConsumerWriteTests, "test_directory_swap_" + _timing + "_" + _replacement, test)
