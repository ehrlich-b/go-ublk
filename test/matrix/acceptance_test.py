"""Synthetic, device-free contract tests; these are never kernel-run evidence."""
import copy
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import acceptance as adapter


class Fixture:
    def __init__(self, root):
        self.root = root
        self.commit = "a" * 40
        self.manifest = {
            "source_commit": self.commit,
            "source_archive": self.put("source.tar", b"synthetic source, not a real archive"),
            "vmm": self.put("qemu", b"synthetic VMM, never executable"),
            "userland": self.put("userland.cpio", b"synthetic userland"),
            "payload": self.put("payload.cpio", b"synthetic payload"),
            "suite_list": self.put("suite-list.txt", b"io/read-write\nfeatures/unsupported\n"),
            "unit_list": self.put("unit-list.txt", b"root\ninternal_ctrl\n"),
            "binaries": {}, "cells": [], "explained_warnings": [],
            "limits": {"guests": 2, "vcpus": 2, "memory_mib": 4096, "vmm_overhead_mib": 512,
                       "memory_max_bytes": 9216 * 1048576, "cpu_quota_us": 400000,
                       "cpu_period_us": 100000, "pids_max": 512, "timeout_s": 1200},
        }
        for name in ["ublk-suite", "ublk-mem", "ublk-loop", "ublk-probe", "verify",
                     "integration/large-io", "unit/root", "unit/internal_ctrl"]:
            self.manifest["binaries"][name] = self.put("binaries/" + name, name.encode())
        self.packet = {"version": 1, "owner": adapter.OWNER, "adapter": "kernels", "candidate_commit": self.commit,
                       "release_claim": False, "broader_matrix_required": True,
                       "dispatch_defaults_changed": False, "lib_ublk_required": False,
                       "runs": [], "pairs": []}
        self.rows = []
        self.runtimes = []
        for index, release in enumerate(["6.12.50", "6.17.1", "6.6.1", "6.8.1", "6.10.1", "6.16.1"]):
            prefix = "cell-" + str(index)
            c = {"id": prefix, "release": release, "role": ["baseline", "regression", *(["remaining"] * 4)][index],
                 "selection_reason": "synthetic regression selection",
                 "kernel": self.put(prefix + "/kernel", release.encode()),
                 "modules": self.put(prefix + "/modules.cpio", b"synthetic modules")}
            c["image"] = self.put(prefix + "/image.cpio", b"synthetic userlandsynthetic payloadsynthetic modules")
            self.manifest["cells"].append(c)
            runtime = {"accel": "kvm", "vcpus": 2, "memory_mib": 4096, "vmm_pid": 1000 + index,
                       "started_at": 110 + (index // 2) * 100, "ended_at": 120 + (index // 2) * 100,
                       "groups": adapter.GROUPS, "profile": "full", "scale": 1, "suite_run": "", "suite_skip": "",
                       "input_hashes": self.hashes(c)}
            self.runtimes.append(runtime)
            tests = ["probe", "integration/large-io", "verify-sweep", "loop-e2e", "io/read-write",
                     "features/unsupported", "unit/root", "unit/internal_ctrl"]
            records = [
                {"meta": {"phase": "boot", "uname": release, "cpus": 2, "mem_kb": 4000000}},
                {"meta": {"phase": "modprobe", "ublk_control": True}},
                {"meta": {"suite_tests": "io/read-write features/unsupported", "suite_scale": 1}},
            ] + [{"test": name, "status": "skip" if name.endswith("unsupported") else "pass",
                  "duration_s": 0.01, "detail": "missing kernel feature" if name.endswith("unsupported") else ""}
                 for name in tests] + [{"meta": {"phase": "done"}}]
            self.rows.append(records)
            row = {"id": prefix, "runtime": self.obj(prefix + "/runtime.json", runtime),
                   "query_kvm": self.obj(prefix + "/query-kvm.json", {"return": {"enabled": True, "present": True}}),
                   "console": self.put(prefix + "/console.log", b"boot\n@@GOUBLK-DMESG-BEGIN@@\nclean\n@@GOUBLK-DMESG-END@@\n"),
                   "dmesg": self.put(prefix + "/dmesg.log", b"clean\n"),
                   "results": self.put(prefix + "/results.log", self.jsonl(records)),
                   "qemu_log": self.put(prefix + "/qemu.log", b""),
                   "timeout": self.obj(prefix + "/timeout.json", {"limit_s": 1200, "timed_out": False,
                                                               "qemu_rc": 0, "stop_reason": "guest-poweroff"}),
                   "cleanup": self.obj(prefix + "/cleanup.json", {"owned_devices_before": [], "owned_devices_after": [],
                                                               "leaked_processes": [], "mounts_after": [],
                                                               "ownership_changes": [], "vmm_exited": True})}
            row["run_json"] = self.obj(prefix + "/run.json", {
                "id": prefix, "kernel": release, "accel": "kvm", "status": "pass", "oops": False,
                "results": [r for r in records if "test" in r],
                "detail": {"go_ublk_commit": self.commit, "qemu_rc": 0, "timeout_s": 1200}})
            row["argv"] = self.obj(prefix + "/argv.json", [str(root / "qemu"),
                "-accel", "kvm", "-cpu", "host", "-m", "4096", "-smp", "2", "-nodefaults", "-no-user-config",
                "-display", "none", "-no-reboot", "-kernel", str(root / c["kernel"]["path"]),
                "-initrd", str(root / c["image"]["path"]), "-append", adapter.APPEND,
                "-serial", "file:" + str(root / row["console"]["path"]),
                "-serial", "file:" + str(root / row["results"]["path"]), "-qmp", "stdio"])
            self.packet["runs"].append(row)
        for index in range(3):
            prefix = "pair-" + str(index)
            caps = {"memory_max": self.put(prefix + "/memory.max", str(9216 * 1048576).encode()),
                    "cpu_max": self.put(prefix + "/cpu.max", b"400000 100000\n"),
                    "pids_max": self.put(prefix + "/pids.max", b"512\n"),
                    "procs_during": self.put(prefix + "/cgroup.procs.during", f"{1000 + 2 * index}\n{1001 + 2 * index}\n".encode()),
                    "procs_after": self.put(prefix + "/cgroup.procs.after", b""),
                    "isolation": self.obj(prefix + "/isolation.json", {"guest_only_ublk": True,
                                          "host_block_devices": [], "host_device_passthrough": False}),
                    "memory_peak_bytes": 8500 * 1048576, "vmm_overhead_reserved_mib": 512,
                    "applied_at": 105 + index * 100, "released_at": 125 + index * 100}
            self.packet["pairs"].append({"cells": ["cell-" + str(index * 2), "cell-" + str(index * 2 + 1)],
                                         "caps": self.obj(prefix + "/caps.json", caps)})
        failure = {"injection": "missing-results-channel", "observed": "harness-failure", "exit_code": 2,
                   "console": self.put("failure/console.log", b"synthetic boot"),
                   "results": self.put("failure/results.log", b""),
                   "checker_output": self.put("failure/checker.log", b"missing results channel"),
                   "teardown": self.obj("failure/teardown.json", adapter.CLEANUP),
                   "cell": "cell-0", "input_hashes": self.runtimes[0]["input_hashes"],
                   "timeout": self.obj("failure/timeout.json", {"limit_s": 1200, "timed_out": False,
                                                               "qemu_rc": 0, "stop_reason": "guest-poweroff"}),
                   "qemu_log": self.put("failure/qemu.log", b"")}
        self.packet["failure_reproduction"] = self.obj("failure/reproduction.json", failure)
        self.path = root / "packet.json"
        self.save()

    def put(self, name, data):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        return {"path": name, "sha256": adapter.sha(data)}

    def obj(self, name, value):
        return self.put(name, json.dumps(value).encode())

    def hashes(self, cell):
        m = self.manifest
        return {"source_archive": m["source_archive"]["sha256"], "payload": m["payload"]["sha256"],
                "userland": m["userland"]["sha256"], "kernel": cell["kernel"]["sha256"],
                "modules": cell["modules"]["sha256"], "image": cell["image"]["sha256"],
                "binaries": {k: v["sha256"] for k, v in m["binaries"].items()}}

    @staticmethod
    def jsonl(rows):
        return ("\n".join(json.dumps(row) for row in rows) + "\n").encode()

    def save(self):
        self.packet["manifest"] = self.obj("manifest.json", self.manifest)
        self.packet["approval"] = self.obj("approval.json", {"owner": adapter.OWNER, "accepted": True,
                                            "manifest_sha256": self.packet["manifest"]["sha256"], "accepted_at": 100})
        self.receipt()

    def receipt(self):
        body = {k: v for k, v in self.packet.items() if k != "handoff_receipt"}
        self.packet["handoff_receipt"] = self.obj("receipt.json", {"owner": adapter.OWNER, "received": True,
                                                       "packet_sha256": adapter.sha(adapter.canonical(body))})
        self.path.write_text(json.dumps(self.packet))


class AcceptanceTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="synthetic-kernels-adapter-")
        self.addCleanup(self.temp.cleanup)
        self.f = Fixture(Path(self.temp.name))

    def check(self, item):
        return adapter.Packet(self.f.path).check(item)["checks"][0]

    def blocked(self, item, reason):
        result = self.check(item)
        self.assertEqual(result["status"], "blocked", result)
        self.assertIn(reason, result["reason"])

    def change(self, ref, update):
        value = json.loads((self.f.root / ref["path"]).read_text())
        update(value)
        ref.update(self.f.obj(ref["path"], value))
        self.f.receipt()

    def test_complete_synthetic_contract_preserves_unsupported(self):
        result = adapter.Packet(self.f.path).check()
        self.assertTrue(all(x["status"] == "evidence-complete" for x in result["checks"]), result)
        self.assertEqual(len(result["checks"][1]["unsupported"]), 6)
        self.assertFalse(result["release_claim"])

    def test_initial_pair_cannot_certify_complete_matrix(self):
        self.f.packet["runs"] = self.f.packet["runs"][:2]
        self.f.packet["pairs"] = self.f.packet["pairs"][:1]
        self.f.receipt()
        result = adapter.Packet(self.f.path, "initial").check()
        self.assertTrue(all(x["status"] == "evidence-complete" for x in result["checks"]), result)
        self.assertEqual(result["remaining_cells"], 4)
        self.blocked("A2", "all selected runs required")

    def test_relative_packet_path_works(self):
        import os
        path = Path(os.path.relpath(self.f.path))
        self.assertEqual(adapter.Packet(path).check("A1")["checks"][0]["status"], "evidence-complete")

    def test_unapproved_manifest_and_changed_input_fail(self):
        self.change(self.f.packet["approval"], lambda a: a.update(accepted=False))
        self.blocked("A1", "explicit owner acceptance")
        self.f.save()
        (self.f.root / "binaries/ublk-suite").write_bytes(b"changed binary")
        for item in adapter.ITEMS:
            self.blocked(item, "artifact hash mismatch")

    def test_wrong_baseline_regression_selection_and_inventory_fail(self):
        self.f.manifest["cells"][0]["release"] = "6.13.1"
        self.f.save()
        self.blocked("A2", "baseline must be Linux 6.12")
        self.f.manifest["cells"][0]["release"] = "6.12.50"
        self.f.manifest["cells"][1]["selection_reason"] = ""
        self.f.save()
        self.blocked("A2", "regression selection reason")
        self.f.manifest["cells"][1]["selection_reason"] = "synthetic regression"
        self.f.manifest["binaries"].pop("unit/root")
        self.f.save()
        self.blocked("A2", "full checker binary inventory")

    def test_missing_failure_reproduction_and_failed_injection_cleanup_fail(self):
        ref = self.f.packet["failure_reproduction"]
        self.change(ref, lambda f: f.update(teardown=self.f.obj("failure/bad-cleanup.json", {"vmm_exited": False})))
        self.blocked("A3", "injected attempt cleanup failed")
        self.f.packet["failure_reproduction"] = None
        self.f.receipt()
        self.blocked("A3", "missing artifact reference")

    def test_device_existence_is_not_kvm_boot(self):
        self.change(self.f.packet["runs"][0]["query_kvm"], lambda q: q["return"].update(enabled=False))
        self.blocked("A1", "query-kvm")

    def test_host_drive_argument_fails(self):
        self.change(self.f.packet["runs"][0]["argv"], lambda a: a.extend(["-drive", "file=/dev/sda"]))
        self.blocked("A1", "QEMU argv")

    def test_missing_serial_boot_fails(self):
        rows = copy.deepcopy(self.f.rows[0])
        rows[0]["meta"].pop("phase")
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", self.f.jsonl(rows))
        self.f.receipt()
        self.blocked("A1", "serial boot evidence")

    def test_overhead_and_aggregate_membership_fail(self):
        self.f.manifest["limits"]["memory_max_bytes"] = 8192 * 1048576
        self.f.save()
        self.blocked("A1", "VMM overhead")
        self.f.manifest["limits"]["memory_max_bytes"] = 9216 * 1048576
        self.f.save()
        self.change(self.f.packet["pairs"][0]["caps"], lambda c: c.update(
            procs_during=self.f.put("pair-0/wrong.procs", b"1000\n")))
        self.blocked("A1", "both VMMs")

    def test_pair_overlap_and_caps_readback_fail(self):
        self.change(self.f.packet["runs"][2]["runtime"], lambda r: r.update(started_at=115))
        self.blocked("A1", "previous pair teardown")
        self.change(self.f.packet["runs"][2]["runtime"], lambda r: r.update(started_at=210))
        self.change(self.f.packet["pairs"][0]["caps"], lambda c: c.update(
            memory_max=self.f.put("pair-0/unlimited.max", b"max\n")))
        self.blocked("A1", "memory.max")

    def test_filters_and_binary_drift_fail(self):
        self.change(self.f.packet["runs"][0]["runtime"], lambda r: r.update(suite_skip="recovery"))
        self.blocked("A2", "filtered or scaled")
        self.change(self.f.packet["runs"][0]["runtime"], lambda r: r.update(suite_skip="", input_hashes={}))
        self.blocked("A2", "inputs differ")

    def test_missing_is_distinct_from_unsupported(self):
        records = [r for r in self.f.rows[0] if r.get("test") != "features/unsupported"]
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", self.f.jsonl(records))
        self.f.receipt()
        self.blocked("A2", "missing checker results: features/unsupported")

    def test_duplicate_malformed_and_failed_results_fail(self):
        for data, reason in [(self.f.jsonl(self.f.rows[0] + [self.f.rows[0][3]]), "duplicate checker"),
                             (b"{invalid}\n", "Expecting property")]:
            with self.subTest(reason=reason):
                self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", data)
                self.f.receipt()
                self.blocked("A2", reason)
        records = copy.deepcopy(self.f.rows[0])
        records[3]["status"] = "fail"
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", self.f.jsonl(records))
        self.f.receipt()
        self.blocked("A2", "original checker failure")

    def test_warning_timeout_cleanup_and_original_output_fail(self):
        row = self.f.packet["runs"][0]
        original = row["console"].copy()
        row["console"] = self.f.put("cell-0/warning.log", b"WARNING: new kernel warning\n")
        self.f.receipt()
        self.blocked("A3", "serial/dmesg")
        row["console"] = original
        self.change(row["timeout"], lambda t: t.update(timed_out=True))
        self.blocked("A3", "timeout/abnormal")
        self.change(row["timeout"], lambda t: t.update(timed_out=False))
        self.change(row["cleanup"], lambda c: c.update(owned_devices_after=[7]))
        self.blocked("A3", "cleanup failure")
        self.change(row["cleanup"], lambda c: c.update(owned_devices_after=[]))
        self.change(row["run_json"], lambda r: r.update(results=[]))
        self.blocked("A3", "original checker output")

    def test_unexplained_warning_and_data_failure_fail(self):
        for line, reason in [("WARNING: new warning", "unexplained kernel warning"),
                             ("BUG: corruption", "kernel/data failure")]:
            with self.subTest(line=line):
                dmesg = line + "\n"
                row = self.f.packet["runs"][0]
                row["dmesg"] = self.f.put("cell-0/dmesg.log", dmesg.encode())
                row["console"] = self.f.put("cell-0/console.log", (
                    "boot\n@@GOUBLK-DMESG-BEGIN@@\n" + dmesg + "@@GOUBLK-DMESG-END@@\n").encode())
                self.f.receipt()
                self.blocked("A3", reason)

    def test_injected_missing_results_channel_is_reproduced(self):
        self.f.packet["runs"][0]["results"] = self.f.put("cell-0/results.log", b"")
        self.f.receipt()
        result = subprocess.run([sys.executable, "-B", str(Path(adapter.__file__)), "check", str(self.f.path),
                                 "--item", "A2"], capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("missing/malformed original checker channel", result.stdout)
        print("Synthetic injected adapter failure; original CLI output follows:\n" + result.stdout, end="")

    def test_release_claim_and_receipt_binding_fail(self):
        self.f.packet["release_claim"] = True
        self.f.receipt()
        self.blocked("A4", "release/default-change authority")
        self.f.packet["release_claim"] = False
        self.f.path.write_text(json.dumps(self.f.packet))
        self.blocked("A4", "owner receipt")

    def test_paths_and_special_files_cannot_open_devices(self):
        packet = adapter.Packet(self.f.path)
        for name in ["/dev/ublk-control", "../outside", "symlink", "fifo"]:
            with self.subTest(name=name):
                if name == "symlink":
                    (self.f.root / name).symlink_to(self.f.root / "qemu")
                if name == "fifo":
                    import os
                    os.mkfifo(self.f.root / name)
                with self.assertRaises(ValueError):
                    packet.artifact({"path": name, "sha256": "a" * 64})

    def test_strict_json(self):
        for data in [b'{"same":1,"same":2}', b'{"number":NaN}', b'{"number":1e500}']:
            with self.subTest(data=data), self.assertRaises(ValueError):
                adapter.decode(data)

    def test_prepare_is_pending_and_does_not_overwrite(self):
        path = self.f.root / "pending.json"
        cmd = [sys.executable, "-B", str(Path(adapter.__file__)), "prepare", str(path)]
        first = subprocess.run(cmd, capture_output=True, text=True, check=False)
        self.assertEqual(first.returncode, 0, first.stderr)
        result = adapter.Packet(path).check()
        self.assertEqual([r["status"] for r in result["checks"]], ["blocked"] * 4)
        before = path.read_bytes()
        second = subprocess.run(cmd, capture_output=True, text=True, check=False)
        self.assertNotEqual(second.returncode, 0)
        self.assertEqual(before, path.read_bytes())


if __name__ == "__main__":
    unittest.main()
