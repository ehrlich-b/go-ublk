"""Synthetic format controls only; no live execution or qualification."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from acceptance_test import Fixture
import acceptance
import packet_audit


class PacketAuditTest(unittest.TestCase):
    def setUp(self):
        retained = os.environ.get("PACKET_AUDIT_EVIDENCE")
        if retained:
            Path(retained).mkdir(parents=True, exist_ok=True)
            self.root = Path(tempfile.mkdtemp(prefix=self._testMethodName + "-", dir=retained))
        else:
            temp = tempfile.TemporaryDirectory(prefix="synthetic-packet-audit-")
            self.addCleanup(temp.cleanup)
            self.root = Path(temp.name)
        self.f = Fixture(self.root)
        self.f.packet["provenance"] = "synthetic-format-control-only"
        self.f.receipt()

    def run_audit(self):
        result = packet_audit.audit(self.f.path)
        (self.root / "audit-result.json").write_text(json.dumps(result, indent=2) + "\n")
        self.assertEqual(result["status"], "HOLD")
        self.assertIs(result["qualified"], False)
        self.assertIs(result["release_complete"], False)
        return result

    def reject(self, reason):
        result = self.run_audit()
        self.assertFalse(result["format_valid"], result)
        self.assertIn(reason, json.dumps(result["missing"]))

    def change(self, ref, mutate):
        obj = json.loads((self.root / ref["path"]).read_bytes())
        mutate(obj)
        ref.update(self.f.obj(ref["path"], obj))
        self.f.receipt()

    def test_complete_synthetic_is_unqualified(self):
        r = self.run_audit()
        self.assertTrue(r["format_valid"])
        self.assertTrue(r["initial_pair_complete"])
        self.assertTrue(r["six_cell_complete"])
        self.assertEqual(len(r["unsupported"]), 6)
        self.assertFalse(r["missing"])
        self.assertIn("source.tar", r["inputs"])
        self.assertEqual(r["inputs"]["binaries/ublk-suite"], self.f.manifest["binaries"]["ublk-suite"]["sha256"])

    def test_initial_pair_is_not_six_cells(self):
        self.f.packet["runs"] = self.f.packet["runs"][:2]
        self.f.packet["pairs"] = self.f.packet["pairs"][:1]
        self.f.receipt()
        r = self.run_audit()
        self.assertTrue(r["format_valid"])
        self.assertTrue(r["initial_pair_complete"])
        self.assertFalse(r["six_cell_complete"])
        self.assertEqual(len(r["unsupported"]), 2)
        self.assertTrue(r["missing"])

    def test_no_synthetic_label_can_qualify(self):
        self.f.packet["provenance"] = "live"
        self.f.receipt()
        self.assertTrue(self.run_audit()["format_valid"])

    def test_pending(self):
        self.f.packet.update(manifest=None, approval=None, runs=[], pairs=[],
                             failure_reproduction=None, handoff_receipt=None)
        self.f.path.write_text(json.dumps(self.f.packet))
        self.reject("missing immutable manifest")

    def test_absolute_path(self):
        self.f.manifest["source_archive"]["path"] = str(self.root / "source.tar")
        self.f.save()
        self.reject("relative and contained")

    def test_traversal_path(self):
        self.f.manifest["source_archive"]["path"] = "../source.tar"
        self.f.save()
        self.reject("relative and contained")

    def test_escaping_symlink(self):
        outside = self.root.parent / (self.root.name + "-sentinel")
        # Owned sibling fixture, retained with its bytes unchanged.
        outside.write_bytes(b"synthetic outside sentinel")
        (self.root / "linked-source").symlink_to(outside)
        self.f.manifest["source_archive"] = {"path": "linked-source", "sha256": acceptance.sha(outside.read_bytes())}
        self.f.save()
        self.reject("regular file")
        self.assertEqual(outside.read_bytes(), b"synthetic outside sentinel")

    def test_linked_directory(self):
        (self.root / "linked-dir").symlink_to(self.root / "binaries", target_is_directory=True)
        self.f.manifest["binaries"]["ublk-suite"]["path"] = "linked-dir/ublk-suite"
        self.f.save()
        self.reject("Not a directory")

    def test_packet_symlink(self):
        linked = self.root / "linked-packet.json"
        linked.symlink_to(self.f.path)
        self.f.path = linked
        self.reject("regular file")

    def test_fifo(self):
        os.mkfifo(self.root / "fifo")
        self.f.manifest["source_archive"]["path"] = "fifo"
        self.f.save()
        self.reject("regular file")

    def test_mixed_candidate(self):
        self.f.packet["candidate_commit"] = "b" * 40
        self.f.receipt()
        self.reject("bind the candidate")

    def test_mixed_run_binary(self):
        self.change(self.f.packet["runs"][0]["runtime"],
                    lambda x: x["input_hashes"]["binaries"].update({"ublk-suite": "b" * 64}))
        self.reject("run inputs differ")

    def test_duplicate_manifest_cell(self):
        self.f.manifest["cells"][1]["id"] = "cell-0"
        self.f.save()
        self.reject("six distinct")

    def test_missing_manifest_cell(self):
        self.f.manifest["cells"].pop()
        self.f.save()
        self.reject("six distinct")

    def test_duplicate_run(self):
        self.f.packet["runs"][1] = self.f.packet["runs"][0]
        self.f.receipt()
        self.reject("all selected runs")

    def test_missing_run(self):
        self.f.packet["runs"].pop(0)
        self.f.receipt()
        self.reject("all selected runs")

    def test_stale_source_hash(self):
        (self.root / "source.tar").write_bytes(b"changed source")
        self.reject("hash mismatch")

    def test_stale_kernel_hash(self):
        (self.root / "cell-0/kernel").write_bytes(b"changed kernel")
        self.reject("hash mismatch")

    def test_stale_image_hash(self):
        (self.root / "cell-0/image.cpio").write_bytes(b"changed image")
        self.reject("hash mismatch")

    def test_stale_inventory_hash(self):
        (self.root / "suite-list.txt").write_bytes(b"filtered")
        self.reject("hash mismatch")

    def test_stale_binary_hash(self):
        (self.root / "binaries/ublk-suite").write_bytes(b"changed binary")
        self.reject("hash mismatch")

    def test_skip_requires_reason(self):
        records = self.f.rows[0]
        for row in records:
            if row.get("status") == "skip":
                row["detail"] = ""
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", self.f.jsonl(records))
        self.f.receipt()
        self.reject("unsupported result needs original reason")

    def test_missing_cleanup(self):
        self.f.packet["runs"][0].pop("cleanup")
        self.f.receipt()
        self.reject("cleanup")

    def test_missing_timeout(self):
        self.f.packet["runs"][0].pop("timeout")
        self.f.receipt()
        self.reject("timeout")

    def test_cleanup_failure(self):
        self.change(self.f.packet["runs"][0]["cleanup"], lambda x: x.update(leaked_processes=[99]))
        self.reject("cleanup failure")

    def test_timeout_failure(self):
        self.change(self.f.packet["runs"][0]["timeout"], lambda x: x.update(timed_out=True))
        self.reject("timeout/abnormal")

    def test_missing_serial(self):
        self.f.packet["runs"][0].pop("console")
        self.f.receipt()
        self.reject("console")

    def test_missing_dmesg(self):
        self.f.packet["runs"][0].pop("dmesg")
        self.f.receipt()
        self.reject("dmesg")

    def test_missing_failure_reproduction(self):
        self.f.packet.pop("failure_reproduction")
        self.f.receipt()
        self.reject("failure_reproduction")

    def test_missing_failure_teardown(self):
        self.change(self.f.packet["failure_reproduction"], lambda x: x.pop("teardown"))
        self.reject("teardown")

    def test_failed_failure_teardown(self):
        ref = self.f.packet["failure_reproduction"]
        self.change(ref, lambda x: x.update(teardown=self.f.obj("failure/bad-teardown.json", {})))
        self.reject("injected attempt cleanup")

    def test_missing_failure_timeout(self):
        self.change(self.f.packet["failure_reproduction"], lambda x: x.pop("timeout"))
        self.reject("timeout")

    def test_missing_checker_is_not_unsupported(self):
        records = self.f.rows[0]
        records[:] = [r for r in records if r.get("test") != "features/unsupported"]
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", self.f.jsonl(records))
        self.f.receipt()
        self.reject("missing checker results")

    def test_cli_is_nonzero_and_read_only(self):
        before = {str(p): acceptance.sha(p.read_bytes()) for p in self.root.rglob("*") if p.is_file()}
        output = self.root / "cli-audit.json"
        run = subprocess.run([sys.executable, "-B", str(Path(packet_audit.__file__)),
                              "--packet", str(self.f.path), "--out", str(output), "--offline"],
                             capture_output=True, text=True)
        (self.root / "cli.log").write_text(run.stdout + run.stderr)
        self.assertEqual(run.returncode, 2)
        self.assertTrue(json.loads(output.read_text())["format_valid"])
        for name, digest in before.items():
            self.assertEqual(acceptance.sha(Path(name).read_bytes()), digest)


if __name__ == "__main__":
    unittest.main()
