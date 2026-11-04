#!/usr/bin/env python3
"""Device-free regression tests for the committed archive consumer audit."""
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]


class ArchiveAudit(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="ublk-audit-test-")
        self.addCleanup(self.tmp.cleanup)
        self.repo = Path(self.tmp.name) / "repo"
        self.repo.mkdir()
        archive = subprocess.check_output(["git", "archive", "HEAD"], cwd=ROOT)
        with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
            tar.extractall(self.repo, filter="data")
        self.git("init", "-q")
        self.git("config", "user.name", "Archive Test")
        self.git("config", "user.email", "archive-test@example.invalid")
        self.commit()

    def git(self, *args):
        subprocess.run(["git", *args], cwd=self.repo, check=True, stdout=subprocess.PIPE)

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-qm", "Fixture")

    def audit(self):
        env = os.environ.copy()
        env.update(GOPROXY="off", GOSUMDB="off", GOWORK="off", GOTOOLCHAIN="local")
        result = subprocess.run(["python3", "scripts/docs/check-create-context.py"],
                                cwd=self.repo, env=env, text=True, stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT)
        print(f"\n{self.id()}: exit={result.returncode}\n{result.stdout}", flush=True)
        return result

    def test_archive_consumer(self):
        result = self.audit()
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("--- PASS: TestPreflight", result.stdout)

    def test_obsolete_import_rejected(self):
        example = self.repo / "examples/create-context/consumer.go"
        example.write_text(example.read_text().replace('"ublk.ehrlich.dev/go-ublk"', '"github.com/obsolete/go-ublk"'))
        self.commit()
        result = self.audit()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("example imports do not match the public module", result.stdout)

    def test_missing_archived_source_rejected(self):
        (self.repo / "backend.go").unlink()
        self.commit()
        result = self.audit()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("consumer preflight failed", result.stdout)

    def test_empty_selection_rejected(self):
        test = self.repo / "examples/create-context/consumer_test.go"
        test.write_text(test.read_text().replace("func TestPreflight(", "func TestRenamed("))
        self.commit()
        result = self.audit()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("consumer preflight failed or was not selected", result.stdout)

    def test_copied_consumer_is_exercised(self):
        example = self.repo / "examples/create-context/consumer.go"
        example.write_text(example.read_text().replace(
            "func CreationFailure(cleanupCtx context.Context, err error) error {",
            'func CreationFailure(cleanupCtx context.Context, err error) error { panic("copied consumer exercised")'))
        readme = self.repo / "README.md"
        readme.write_text(readme.read_text().replace(
            "func CreationFailure(cleanupCtx context.Context, err error) error {",
            'func CreationFailure(cleanupCtx context.Context, err error) error { panic("copied consumer exercised")'))
        self.commit()
        result = self.audit()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("copied consumer exercised", result.stdout)

    def test_working_readme_mismatch_rejected(self):
        readme = self.repo / "README.md"
        readme.write_text(readme.read_text().replace("func Serve(serveCtx", "func Changed(serveCtx", 1))
        result = self.audit()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("README creation example differs from the external consumer", result.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
