#!/usr/bin/env python3
"""Read-only kernels evidence adapter for the disposable acceptance owner.

This command never boots guests, opens devices, runs checkers, or grants release
authority. See acceptance.md for the producer contract and trust boundary.
"""
import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import re
import stat
import subprocess
import sys

import report

OWNER = "ublk-retro-go-acceptance"
GROUPS = ["probe", "unit", "largeio", "verify", "loop", "suite"]
APPEND = ("console=ttyS0,115200 panic=-1 random.trust_cpu=on rdinit=/init "
          "possible_cpus=8 goublk.profile=full goublk.scale=1")
ITEMS = ["A1", "A2", "A3", "A4"]
CLEANUP = {"owned_devices_before": [], "owned_devices_after": [], "leaked_processes": [],
           "mounts_after": [], "ownership_changes": [], "vmm_exited": True}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def unique(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "duplicate JSON key: " + key)
        result[key] = value
    return result


def decode(data):
    def finite(value):
        result = float(value)
        require(math.isfinite(result), "non-finite JSON number: " + value)
        return result
    return json.loads(data, object_pairs_hook=unique,
                      parse_float=finite,
                      parse_constant=lambda value: (_ for _ in ()).throw(
                          ValueError("non-finite JSON number: " + value)))


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def number(value):
    return type(value) in (int, float) and math.isfinite(value)


class Packet:
    def __init__(self, path, stage="complete"):
        self.root = path.absolute().parent.resolve()
        self.data = decode(self.regular(self.root / path.name))
        self.stage = stage

    def regular(self, path):
        # Reject links and special files before opening, including links in parents.
        path = Path(path).absolute()
        require(path.is_relative_to(self.root), "artifact escapes packet directory")
        for part in [path, *path.parents]:
            if part == self.root:
                break
            require(not part.is_symlink(), "artifact is a symlink: " + str(part))
        require(stat.S_ISREG(path.stat().st_mode), "artifact must be a regular file")
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            require(stat.S_ISREG(os.fstat(stream.fileno()).st_mode), "artifact changed type")
            return stream.read()

    def artifact(self, ref):
        require(isinstance(ref, dict) and set(ref) == {"path", "sha256"},
                "missing artifact reference (path, sha256)")
        name = ref["path"]
        require(isinstance(name, str) and name and not Path(name).is_absolute()
                and ".." not in Path(name).parts, "artifact path must be relative and contained")
        require(re.fullmatch(r"[0-9a-f]{64}", ref["sha256"] or ""), "invalid SHA-256")
        data = self.regular(self.root / name)
        require(sha(data) == ref["sha256"], "artifact hash mismatch: " + name)
        return data

    def obj(self, ref):
        return decode(self.artifact(ref))

    def approved(self):
        p = self.data
        require(type(p.get("version")) is int and p["version"] == 1 and p.get("owner") == OWNER
                and p.get("adapter") == "kernels", "wrong packet version, owner or adapter")
        require(p.get("manifest") is not None,
                "missing immutable manifest; owner acceptance and live guest evidence required")
        m = self.obj(p["manifest"])
        a = self.obj(p.get("approval"))
        require(a.get("owner") == OWNER and a.get("accepted") is True
                and a.get("manifest_sha256") == p["manifest"]["sha256"]
                and number(a.get("accepted_at")) and a["accepted_at"] > 0,
                "explicit owner acceptance of this exact manifest required")
        require(re.fullmatch(r"[0-9a-f]{40}", m.get("source_commit", "")), "immutable source commit required")
        require(m["source_commit"] == p.get("candidate_commit"), "manifest must bind the candidate source commit")
        self.artifact(m["source_archive"])
        for field in ("binaries",):
            require(isinstance(m[field], dict) and m[field], "binary inventory required")
            for ref in m[field].values():
                self.artifact(ref)
        for field in ("userland", "payload", "suite_list", "unit_list"):
            self.artifact(m[field])
        self.artifact(m["vmm"])
        required = {"ublk-suite", "ublk-mem", "ublk-loop", "ublk-probe", "verify", "integration/large-io"}
        required.update("unit/" + u for u in self.artifact(m["unit_list"]).decode().splitlines())
        require(required <= m["binaries"].keys(), "full checker binary inventory required")
        cells = m["cells"]
        require(len(cells) == 6 and len({c["id"] for c in cells}) == 6, "six distinct manifest cells required")
        require([c["role"] for c in cells] == ["baseline", "regression"] + ["remaining"] * 4,
                "first pair must be baseline and manifest-selected regression")
        require(re.match(r"^6\.12(?:[.-]|$)", cells[0]["release"]), "baseline must be Linux 6.12")
        require(bool(cells[1].get("selection_reason", "").strip()), "regression selection reason required")
        for c in cells:
            for field in ("kernel", "modules", "image"):
                self.artifact(c[field])
            image = self.artifact(m["userland"]) + self.artifact(m["payload"]) + self.artifact(c["modules"])
            require(sha(image) == c["image"]["sha256"], "image must contain frozen userland, payload and modules")
        return m, a

    def runs(self, m):
        rows = self.data["runs"]
        cells = m["cells"][:2] if self.stage == "initial" else m["cells"]
        require([r["id"] for r in rows] == [c["id"] for c in cells],
                "all selected runs required in manifest order; missing is not unsupported")
        return [(c, r, self.obj(r["runtime"])) for c, r in zip(cells, rows)]

    def a1(self):
        m, approval = self.approved()
        limits = m["limits"]
        require(limits["guests"] == 2 and limits["vcpus"] == 2 and limits["memory_mib"] == 4096,
                "two 2-vCPU/4096-MiB guests required")
        for key in ("guests", "vcpus", "memory_mib", "memory_max_bytes", "vmm_overhead_mib",
                    "cpu_quota_us", "cpu_period_us", "pids_max", "timeout_s"):
            require(type(limits[key]) is int and limits[key] > 0, "positive resource limit required: " + key)
        require(limits["memory_max_bytes"] == 2 * (4096 + limits["vmm_overhead_mib"]) * 1048576,
                "aggregate memory must reserve VMM overhead separately for each guest")
        runs = self.runs(m)
        pairs = self.data["pairs"]
        require(len(pairs) == (1 if self.stage == "initial" else 3), "one initial or three complete capped pairs required")
        previous_end = approval["accepted_at"]
        for index, pair in enumerate(pairs):
            rows = runs[index * 2:index * 2 + 2]
            require(pair["cells"] == [c["id"] for c, _, _ in rows], "pair differs from approved order")
            starts, ends = [], []
            for c, row, runtime in rows:
                require(runtime["accel"] == "kvm" and runtime["vcpus"] == 2
                        and runtime["memory_mib"] == 4096, "KVM guest resources differ")
                qmp = self.obj(row["query_kvm"])
                require(qmp.get("return") == {"enabled": True, "present": True},
                        "query-kvm must prove enabled KVM; device existence is insufficient")
                meta = [r["meta"] for r in self.records(row) if "meta" in r]
                require(any(x.get("phase") == "boot" and x.get("uname") == c["release"]
                            and x.get("cpus") == 2 and number(x.get("mem_kb"))
                            and 3584 * 1024 <= x["mem_kb"] <= 4096 * 1024 for x in meta),
                        "serial boot evidence for this 2-vCPU/4-GiB guest required")
                argv = self.obj(row["argv"])
                # Fixed allowlist: no drives, device passthrough, network, configs or arbitrary append.
                expected = ["-accel", "kvm", "-cpu", "host", "-m", "4096", "-smp", "2",
                            "-nodefaults", "-no-user-config", "-display", "none", "-no-reboot",
                            "-kernel", str(self.root / c["kernel"]["path"]),
                            "-initrd", str(self.root / c["image"]["path"]), "-append", APPEND,
                            "-serial", "file:" + str(self.root / row["console"]["path"]),
                            "-serial", "file:" + str(self.root / row["results"]["path"]),
                            "-qmp", "stdio"]
                require(isinstance(argv, list) and len(argv) == len(expected) + 1
                        and argv[0] == str(self.root / m["vmm"]["path"])
                        and argv[1:] == expected, "QEMU argv differs from isolated unfiltered contract")
                require(number(runtime["started_at"]) and number(runtime["ended_at"])
                        and previous_end <= runtime["started_at"] < runtime["ended_at"],
                        "guests must start after approval and previous pair teardown")
                starts.append(runtime["started_at"])
                ends.append(runtime["ended_at"])
            require(max(starts) < min(ends), "both guests must demonstrably boot in the same pair")
            caps = self.obj(pair["caps"])
            require(number(caps["applied_at"]) and number(caps["released_at"])
                    and previous_end <= caps["applied_at"] <= min(starts)
                    and caps["released_at"] >= max(ends), "caps must cover boot through pair teardown")
            pids = [runtime["vmm_pid"] for _, _, runtime in rows]
            require(all(type(pid) is int and pid > 0 for pid in pids) and len(set(pids)) == 2
                    and sorted(self.artifact(caps["procs_during"]).decode().split()) == sorted(map(str, pids)),
                    "both VMMs must belong to the aggregate cgroup")
            require(self.artifact(caps["memory_max"]).decode().strip() == str(limits["memory_max_bytes"]),
                    "aggregate memory.max readback differs")
            require(self.artifact(caps["cpu_max"]).decode().split() ==
                    [str(limits["cpu_quota_us"]), str(limits["cpu_period_us"])], "aggregate cpu.max differs")
            require(self.artifact(caps["pids_max"]).decode().strip() == str(limits["pids_max"]),
                    "aggregate pids.max differs")
            require(self.artifact(caps["procs_after"]).strip() == b"", "aggregate cgroup has survivors")
            isolation = self.obj(caps["isolation"])
            require(isolation == {"guest_only_ublk": True, "host_block_devices": [],
                                  "host_device_passthrough": False}, "host device exposure or absent isolation evidence")
            require(number(caps["memory_peak_bytes"]) and 0 < caps["memory_peak_bytes"] <= limits["memory_max_bytes"]
                    and caps["vmm_overhead_reserved_mib"] == limits["vmm_overhead_mib"], "resource reservation/peak differs")
            previous_end = caps["released_at"]

    def a2(self):
        m, _ = self.approved()
        suite = self.artifact(m["suite_list"]).decode().splitlines()
        units = self.artifact(m["unit_list"]).decode().splitlines()
        require(suite and units and len(set(suite)) == len(suite) and len(set(units)) == len(units),
                "complete suite -list and unit package lists required")
        expected = ["probe", "integration/large-io", "verify-sweep", "loop-e2e"] + suite + ["unit/" + u for u in units]
        require(len(set(expected)) == len(expected), "duplicate inventory name")
        unsupported = []
        for c, row, runtime in self.runs(m):
            hashes = {"source_archive": m["source_archive"]["sha256"], "payload": m["payload"]["sha256"],
                      "userland": m["userland"]["sha256"], "kernel": c["kernel"]["sha256"],
                      "modules": c["modules"]["sha256"], "image": c["image"]["sha256"],
                      "binaries": {k: v["sha256"] for k, v in m["binaries"].items()}}
            require(runtime["input_hashes"] == hashes, "run inputs differ from immutable manifest")
            require(runtime["groups"] == GROUPS and runtime["profile"] == "full"
                    and runtime["scale"] == 1 and runtime["suite_run"] == "" and runtime["suite_skip"] == "",
                    "filtered or scaled inventory is not acceptance")
            records = self.records(row)
            results = [r for r in records if "test" in r]
            names = [r["test"] for r in results]
            require(len(names) == len(set(names)), "duplicate checker result")
            missing = set(expected) - set(names)
            require(not missing, "missing checker results: " + ", ".join(sorted(missing)))
            require(set(names) == set(expected), "unexpected/hygiene checker results must be investigated")
            for result in results:
                require(result["status"] in ("pass", "skip"), "original checker failure: " + result["test"])
                require(number(result.get("duration_s")) and result["duration_s"] >= 0, "invalid checker duration")
                if result["status"] == "skip":
                    require(bool(result.get("detail", "").strip()), "unsupported result needs original reason")
                    unsupported.append({"cell": c["id"], **result})
            meta = [r["meta"] for r in records if "meta" in r]
            require(any(x.get("suite_tests", "").split() == suite and x.get("suite_scale") == 1 for x in meta),
                    "guest suite inventory differs from frozen -list")
        return unsupported

    def records(self, row):
        lines = self.artifact(row["results"]).decode().splitlines()
        require(lines and all(line.strip() for line in lines), "missing/malformed original checker channel")
        records = [decode(line) for line in lines]
        require(all(isinstance(r, dict) and (("meta" in r) != ("test" in r)) for r in records),
                "unknown original checker record")
        return records

    def a3(self):
        m, _ = self.approved()
        for c, row, runtime in self.runs(m):
            console = self.artifact(row["console"]).decode()
            dmesg = self.artifact(row["dmesg"]).decode()
            require(dmesg.strip() and "@@GOUBLK-DMESG-BEGIN@@\n" + dmesg + "@@GOUBLK-DMESG-END@@" in console,
                    "full serial/dmesg evidence required")
            explained = m.get("explained_warnings", [])
            require(all(x.get("line") and x.get("reason", "").strip() for x in explained), "warning explanation missing")
            for line in console.splitlines():
                require(not report.OOPS_RE.search(line) and "Out of memory:" not in line, "kernel/data failure: " + line)
                if "WARNING:" in line or report.WARN_RE.search(line):
                    require(any(x["line"] == line for x in explained), "unexplained kernel warning: " + line)
            self.artifact(row["qemu_log"])
            records = self.records(row)
            meta = [x["meta"] for x in records if "meta" in x]
            require([x["phase"] for x in meta if "phase" in x] == ["boot", "modprobe", "done"],
                    "boot/module/completion phases missing or duplicated")
            require(meta[0].get("uname") == c["release"] and meta[0].get("cpus") == 2,
                    "booted guest kernel/CPU differs")
            require(any(x.get("ublk_control") is True for x in meta), "guest ublk unavailable")
            run = self.obj(row["run_json"])
            original = [x for x in records if "test" in x]
            require(run["id"] == c["id"] and run["kernel"] == c["release"] and run["accel"] == "kvm"
                    and run["status"] == "pass" and run["oops"] is False, "original matrix run did not pass")
            normalized = [{"test": x["test"], "status": x["status"], "duration_s": round(float(x["duration_s"]), 2),
                           "detail": x.get("detail", "")} for x in original]
            require(run["results"] == normalized and all(x["status"] in ("pass", "skip") for x in original),
                    "run.json differs from original checker output or contains failures")
            require(run["detail"]["go_ublk_commit"] == m["source_commit"], "source commit differs")
            require(run["detail"]["qemu_rc"] == 0 and run["detail"]["timeout_s"] == m["limits"]["timeout_s"],
                    "original matrix exit/timeout differs")
            timeout = self.obj(row["timeout"])
            require(timeout == {"limit_s": m["limits"]["timeout_s"], "timed_out": False,
                                "qemu_rc": 0, "stop_reason": "guest-poweroff"}, "timeout/abnormal poweroff fails")
            require(runtime["ended_at"] - runtime["started_at"] <= m["limits"]["timeout_s"], "wall-clock timeout exceeded")
            cleanup = self.obj(row["cleanup"])
            require(cleanup == CLEANUP, "data ownership or cleanup failure")
        failure = self.obj(self.data["failure_reproduction"])
        require(failure["injection"] == "missing-results-channel" and failure["observed"] == "harness-failure"
                and type(failure["exit_code"]) is int and failure["exit_code"] != 0, "injected harness failure not reproduced")
        # Preserve the failed attempt as well as the diagnosis; it is never a passing cell.
        require(self.artifact(failure["console"]).strip(), "injected attempt serial missing")
        require(not self.artifact(failure["results"]).strip(), "injection did not remove results channel")
        require(b"missing" in self.artifact(failure["checker_output"]).lower(), "original injection diagnosis missing")
        require(self.obj(failure["teardown"]) == CLEANUP, "injected attempt cleanup failed")
        first = self.runs(m)[0]
        require(failure["cell"] == first[0]["id"] and failure["input_hashes"] == first[2]["input_hashes"],
                "injected attempt inputs differ from baseline")
        require(self.obj(failure["timeout"]) == {"limit_s": m["limits"]["timeout_s"], "timed_out": False,
                                               "qemu_rc": 0, "stop_reason": "guest-poweroff"},
                "injected attempt timeout/poweroff failed")
        self.artifact(failure["qemu_log"])

    def a4(self):
        self.approved()
        p = self.data
        require(p.get("release_claim") is False and p.get("broader_matrix_required") is True
                and p.get("dispatch_defaults_changed") is False and p.get("lib_ublk_required") is False,
                "kernels packet cannot grant release/default-change authority or require lib-ublk")
        receipt = self.obj(p["handoff_receipt"])
        body = {k: v for k, v in p.items() if k != "handoff_receipt"}
        require(receipt.get("owner") == OWNER and receipt.get("received") is True
                and receipt.get("packet_sha256") == sha(canonical(body)), "existing owner receipt for this packet required")

    def check(self, item=None):
        rows = []
        for key in ([item] if item else ITEMS):
            try:
                detail = getattr(self, key.lower())()
                rows.append({"id": key, "status": "evidence-complete", "unsupported": detail or []})
            except (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError) as error:
                rows.append({"id": key, "status": "blocked", "reason": str(error)})
        return {"owner": OWNER, "adapter": "kernels", "stage": self.stage,
                "remaining_cells": 4 if self.stage == "initial" else 0, "release_claim": False, "checks": rows}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    prepare = sub.add_parser("prepare", help="write an explicitly pending handoff packet")
    prepare.add_argument("output", type=Path)
    check = sub.add_parser("check", help="check existing evidence without executing it")
    check.add_argument("packet", type=Path)
    check.add_argument("--item", choices=ITEMS)
    check.add_argument("--stage", choices=("initial", "complete"), default="complete")
    args = parser.parse_args()
    if args.command == "prepare":
        repo = Path(__file__).resolve().parents[2]
        require(not args.output.resolve().is_relative_to(repo), "write evidence outside checkout")
        candidate = subprocess.check_output(["git", "-C", str(repo), "rev-parse", "HEAD"], text=True).strip()
        pending = {"version": 1, "owner": OWNER, "adapter": "kernels", "candidate_commit": candidate,
                   "release_claim": False, "broader_matrix_required": True, "dispatch_defaults_changed": False,
                   "lib_ublk_required": False, "manifest": None, "approval": None, "runs": [], "pairs": [],
                   "failure_reproduction": None, "handoff_receipt": None}
        with args.output.open("x") as output:
            output.write(json.dumps(pending, indent=2) + "\n")
        print("Pending kernels handoff packet: " + str(args.output))
        return 0
    try:
        result = Packet(args.packet, args.stage).check(args.item)
    except (OSError, ValueError) as error:
        print(json.dumps({"status": "blocked", "reason": str(error)}))
        return 2
    print(json.dumps(result, indent=2))
    return 2 if any(r["status"] == "blocked" for r in result["checks"]) else 0


if __name__ == "__main__":
    sys.exit(main())
