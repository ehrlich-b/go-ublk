#!/usr/bin/env python3
"""Device-free regression tests for the committed archive consumer audit."""
import io
import os
from pathlib import Path
import re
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
        self.git("config", "user.name", "Bryan Ehrlich")
        self.git("config", "user.email", "ehrlich.bryan@gmail.com")
        self.commit()

    def git(self, *args):
        subprocess.run(["git", *args], cwd=self.repo, check=True, stdout=subprocess.PIPE)

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-qm", "Record archive audit fixture.")

    def audit(self, expected_exit=0):
        env = os.environ.copy()
        env.update(GOPROXY="off", GOSUMDB="off", GOWORK="off", GOTOOLCHAIN="local")
        result = subprocess.run(["python3", "scripts/docs/check-create-context.py"],
                                cwd=self.repo, env=env, text=True, stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT)
        print(f"\n{self.id()}: expected_exit={expected_exit} observed_exit={result.returncode}\n{result.stdout}", flush=True)
        return result

    def test_archive_consumer(self):
        result = self.audit()
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("--- PASS: TestPreflight", result.stdout)

    def test_obsolete_import_rejected(self):
        example = self.repo / "examples/create-context/consumer.go"
        example.write_text(example.read_text().replace('"ublk.ehrlich.dev/go-ublk"', '"github.com/obsolete/go-ublk"'))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("example imports do not match the public module", result.stdout)

    def test_missing_archived_source_rejected(self):
        (self.repo / "backend.go").unlink()
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("consumer preflight failed", result.stdout)

    def test_empty_selection_rejected(self):
        test = self.repo / "examples/create-context/consumer_test.go"
        test.write_text(test.read_text().replace("func TestPreflight(", "func TestRenamed("))
        self.commit()
        result = self.audit(expected_exit="nonzero")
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
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("copied consumer exercised", result.stdout)

    def test_working_readme_mismatch_rejected(self):
        readme = self.repo / "README.md"
        readme.write_text(readme.read_text().replace("func Serve(serveCtx", "func Changed(serveCtx", 1))
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("README creation example differs from the external consumer", result.stdout)

    def test_named_cancellation_and_cleanup_cases(self):
        result = self.audit()
        self.assertEqual(result.returncode, 0, result.stdout)
        for name in ("TestCancelledBeforeDispatch", "TestCancelledAfterOwnership",
                     "TestCleanupFailureRetry", "TestCleanupRetryStillFailed", "TestCleanupWaitPending",
                     "TestCreateContextProductionPath", "TestCreateContextCancellationBarriers",
                     "TestCreateCleanupPublicController"):
            with self.subTest(case=name):
                self.assertIn(f"--- PASS: {name} (", result.stdout)
        self.assertIn("expected/observed:", result.stdout)

    def test_missing_named_receipt_case_rejected(self):
        test = self.repo / "examples/create-context/consumer_test.go"
        test.write_text(test.read_text().replace("func TestCleanupFailureRetry(", "func TestRenamedRetry("))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("required consumer case failed or was not selected: TestCleanupFailureRetry", result.stdout)

    def test_all_consumer_cases_unselected_rejected(self):
        test = self.repo / "examples/create-context/consumer_test.go"
        test.write_text(re.sub(r"func Test", "func Unselected", test.read_text()))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("[no tests to run]", result.stdout)
        self.assertIn("consumer preflight failed or was not selected", result.stdout)

    def test_all_archived_api_cases_unselected_rejected(self):
        for name in ("create_context_transport_test.go", "create_cleanup_integration_test.go"):
            test = self.repo / name
            test.write_text(re.sub(r"func Test", "func Unselected", test.read_text()))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("[no tests to run]", result.stdout)
        self.assertIn("archived public API fake tests failed or were not selected", result.stdout)

    def mutate_reporting(self, before, after):
        # Keep the excerpt equality check satisfied so execution must catch the
        # broken behavior in the copied consumer, rather than a docs mismatch.
        for name in ("examples/create-context/consumer.go", "README.md"):
            path = self.repo / name
            text = path.read_text()
            self.assertEqual(text.count(before), 1, name)
            path.write_text(text.replace(before, after))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        return result

    def test_cancelled_after_ownership_silent_success_rejected(self):
        result = self.mutate_reporting(
            "return errors.Join(cause, errors.New(disposition), cleanupErr, waitErr)",
            "_ = errors.Join(cause, errors.New(disposition), cleanupErr, waitErr); return nil")
        self.assertIn("--- FAIL: TestCancelledAfterOwnership", result.stdout)

    def test_cancelled_before_dispatch_silent_success_rejected(self):
        result = self.mutate_reporting(
            "return cause // No receipt: do not infer the stage from cancellation alone.",
            "return nil // No receipt: do not infer the stage from cancellation alone.")
        self.assertIn("--- FAIL: TestCancelledBeforeDispatch", result.stdout)

    def test_failed_cleanup_without_retry_rejected(self):
        result = self.mutate_reporting(
            "if waitErr == nil && result.State == ublk.CreationCleanupFailed {",
            "if false && waitErr == nil && result.State == ublk.CreationCleanupFailed {")
        self.assertIn("--- FAIL: TestCleanupFailureRetry", result.stdout)
        self.assertIn("owners=1", result.stdout)

    def test_cleanup_failure_erased_by_successful_retry_rejected(self):
        result = self.mutate_reporting(
            "cleanupErr = errors.Join(cleanupErr, result.Err)", "cleanupErr = result.Err")
        self.assertIn("--- FAIL: TestCleanupFailureRetry", result.stdout)

    def test_cleanup_wait_skipped_rejected(self):
        result = self.mutate_reporting(
            "result, waitErr := cleanup.Wait(cleanupCtx)",
            "result, waitErr := (ublk.CreationCleanupResult{State: ublk.CreationCleanupDeleted}), error(nil)")
        self.assertIn("--- FAIL: TestCancelledAfterOwnership", result.stdout)
        self.assertIn("waits=0 retries=0 owners=1", result.stdout)

    def test_real_receipt_handoff(self):
        result = self.audit()
        self.assertEqual(result.returncode, 0, result.stdout)
        for name in ("cancelled_after_ownership", "cleanup_failure_retry"):
            self.assertIn(f"--- PASS: TestCreationFailurePublicReceipt/{name} (", result.stdout)
        self.assertIn("real CreationError passed through CreationFailure", result.stdout)
        self.assertIn("deletes=2 devices=0 owners=0", result.stdout)

    def test_creation_failure_handoff_skipped_rejected(self):
        result = self.mutate_reporting(
            "return reportCreationFailure(cleanupCtx, cause, creation.Cleanup)", "return cause")
        for name in ("cancelled_after_ownership", "cleanup_failure_retry"):
            self.assertIn(f"--- FAIL: TestCreationFailurePublicReceipt/{name} (", result.stdout)
        self.assertIn("caller skipped pending receipt wait", result.stdout)

    def test_public_receipt_handoff_unselected_rejected(self):
        test = self.repo / "create_context_consumer_test.go"
        test.write_text(test.read_text().replace("func TestCreationFailurePublicReceipt(", "func Unselected("))
        self.commit()
        result = self.audit(expected_exit="nonzero")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("[no tests to run]", result.stdout)
        self.assertIn("copied consumer public receipt handoff failed or was not selected", result.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
