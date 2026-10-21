#!/usr/bin/env python3
"""Offline raw-driver comparison plan and fio receipt analysis. Never runs I/O."""
import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import re
import stat
import statistics
import sys

TARGETS = ("brd", "zram", "go-ublk", "lib-ublk")
QUEUES = (1, 2, 4, 8)
WORKLOADS = (("randread", "4k"), ("randwrite", "4k"),
             ("read", "128k"), ("write", "128k"))
REPEATS = 5
SIZE = 32 * 1024**3


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def plan(config):
    """CPU numbers are supplied by the operator, never guessed from this host."""
    queue_cpus, fio_cpus = config["queue_cpus"], config["fio_cpus"]
    require(len(queue_cpus) == len(fio_cpus) == 8, "need eight queue and eight fio CPUs")
    all_cpus = queue_cpus + fio_cpus
    require(all(type(c) is int and c >= 0 for c in all_cpus)
            and len(set(all_cpus)) == 16, "CPU sets must be disjoint and unique")
    require(set(config["devices"]) == set(TARGETS), "need all four targets")
    require(len(set(config["devices"].values())) == 4, "devices must be distinct")
    for device in config["devices"].values():
        require(device.startswith("/dev/") and ".." not in Path(device).parts,
                "use absolute device paths")
    runs = []
    # Both complete A/A blocks precede every comparison. Five repeats in each
    # block let the noise bound include within-block spread as well as drift.
    for phase in ("aa-a", "aa-b", "compare"):
        for repeat in range(REPEATS):
            targets = ("go-ublk",) if phase != "compare" else TARGETS
            targets = targets[repeat % len(targets):] + targets[:repeat % len(targets)]
            for q in QUEUES:
                for rw, bs in WORKLOADS:
                    for depth in (1, 32):
                        for target in targets:
                            name = f"{phase}-{target}-q{q}-{rw}-d{depth}-r{repeat}"
                            options = dict(name=name, filename=config["devices"][target],
                                           rw=rw, bs=bs, iodepth=str(depth), numjobs=str(q),
                                           size=str(SIZE // q), offset_increment=str(SIZE // q),
                                           ioengine="libaio", direct="1", time_based="1",
                                           runtime="30", ramp_time="5", group_reporting="1",
                                           lat_percentiles="1", percentile_list="50:99",
                                           cpus_allowed=",".join(map(str, fio_cpus[:q])),
                                           cpus_allowed_policy="split", refill_buffers="1",
                                           buffer_compress_percentage="0", randrepeat="1")
                            runs.append(dict(id=name, phase=phase, target=target, queues=q,
                                             rw=rw, bs=bs, depth=depth, repeat=repeat,
                                             queue_cpus=queue_cpus[:q], options=options,
                                             argv=["fio"] + [f"--{k}={v}" for k, v in options.items()]
                                             + ["--output-format=json", f"--output={name}.json"]))
    return dict(version=1, status="UNMEASURED", host="forge2-vm", size_bytes=SIZE,
                repeats=REPEATS, config=config, runs=runs)


def check_access(paths, uid=None, stat_fn=os.stat, access_fn=os.access):
    """Metadata only. Tests inject permission denial without touching /dev."""
    require((os.geteuid() if uid is None else uid) != 0, "refuse root; no escalation")
    require(bool(paths), "ublk character devices must be listed explicitly")
    require(len(set(paths)) == len(paths)
            and all(re.fullmatch(r"/dev/ublkc[0-9]+", path) for path in paths),
            "list distinct /dev/ublkcN character devices")
    for path in ["/dev/ublk-control"] + list(paths):
        require(stat.S_ISCHR(stat_fn(path).st_mode), f"not a character device: {path}")
        require(access_fn(path, os.R_OK | os.W_OK),
                f"administrator must grant read/write access to {path}")


def positive(value):
    require(type(value) in (int, float) and math.isfinite(value) and value > 0,
            "metric must be finite and positive")
    return value


def fio_metrics(doc, run):
    require(len(doc["jobs"]) == 1, "need one fio group report")
    job = doc["jobs"][0]
    require(job["error"] == 0 and job["jobname"] == run["id"], "fio failed or wrong job")
    options = {**doc.get("global options", {}), **job["job options"]}
    require(all(str(options.get(k)) == str(v) for k, v in run["options"].items() if k != "name"),
            "fio options differ from plan")
    io = job["read" if run["rw"] in ("read", "randread") else "write"]
    require(io["runtime"] >= 29000 and io["total_ios"] > 0, "short or empty fio run")
    percentile = io["lat_ns"]["percentile"]
    p50, p99 = positive(percentile["50.000000"]), positive(percentile["99.000000"])
    require(p99 >= p50, "p99 latency below p50")
    return dict(iops=positive(io["iops"]), lat_p50_ns=p50, lat_p99_ns=p99)


def read_receipt(root, relative, sha256):
    path = (root / relative).resolve()
    require(path.is_relative_to(root.resolve()), "receipt outside input directory")
    require(path.is_file(), f"missing receipt: {relative}")
    data = path.read_bytes()
    require(digest(data) == sha256, f"receipt hash mismatch: {relative}")
    return data


def summarize(samples):
    result = {key: statistics.median(s[key] for s in samples) for key in samples[0]}
    # Nearest-rank p99 of the five run-average IOPS values, not an I/O tail
    # latency or the inverse of one. Five repeats make this the maximum.
    result["iops_run_p99"] = sorted(s["iops"] for s in samples)[math.ceil(.99 * len(samples)) - 1]
    return result


def analyze(p, manifest, root):
    require(p == plan(p["config"]), "modified or incompatible plan")
    require(manifest["plan_sha256"] == digest(canonical(p)), "wrong plan digest")
    require(type(manifest["synthetic"]) is bool, "explicit synthetic flag required")
    # The host receipt is retained and hashed, but is operator evidence, not
    # machine verification of hardware topology or of a privileged setup.
    host = json.loads(read_receipt(root, manifest["host_receipt"], manifest["host_sha256"]))
    require(host["hostname"] == p["host"] and host["size_bytes"] == SIZE,
            "wrong host or device size")
    require(host["queue_cpus"] == p["config"]["queue_cpus"]
            and host["fio_cpus"] == p["config"]["fio_cpus"], "wrong CPU placement")
    require(set(host["isolated_cpus"]) >= set(host["queue_cpus"] + host["fio_cpus"]),
            "CPUs must be isolated")
    require(host["uid"] > 0 and host["precondition_passed"] is True, "missing access precondition")
    require(len(manifest["runs"]) == len(p["runs"]), "incomplete run matrix")
    groups, hashes = {}, {}
    previous_end = 0
    for run, receipt in zip(p["runs"], manifest["runs"]):
        require(receipt["id"] == run["id"], "run order differs; A/A must come first")
        require(receipt["exit_code"] == 0, "failed command receipt")
        require(receipt["started_ns"] > previous_end
                and receipt["finished_ns"] > receipt["started_ns"], "overlapping or unordered runs")
        previous_end = receipt["finished_ns"]
        require(receipt["argv"] == run["argv"], "command receipt differs from plan")
        read_receipt(root, receipt["log"], receipt["log_sha256"])
        hashes[receipt["log"]] = receipt["log_sha256"]
        data = read_receipt(root, receipt["fio"], receipt["sha256"])
        hashes[receipt["fio"]] = receipt["sha256"]
        metrics = fio_metrics(json.loads(data), run)
        key = (run["phase"], run["target"], run["queues"], run["rw"], run["depth"])
        groups.setdefault(key, []).append(metrics)
    rows = []
    for q in QUEUES:
        for rw, bs in WORKLOADS:
            for depth in (1, 32):
                aa = [groups[phase, "go-ublk", q, rw, depth] for phase in ("aa-a", "aa-b")]
                a, b = map(summarize, aa)
                noise = {}
                for metric in a:
                    if metric == "iops_run_p99":
                        values = [s["iops"] for block in aa for s in block]
                    else:
                        values = [s[metric] for block in aa for s in block]
                    noise[metric] = max(abs(a[metric] - b[metric]) / min(a[metric], b[metric]),
                                        (max(values) - min(values)) / min(values))
                summaries = {t: summarize(groups["compare", t, q, rw, depth]) for t in TARGETS}
                for target, summary in summaries.items():
                    ratios = {}
                    for floor in ("brd", "zram"):
                        ratios[floor] = {
                            k: dict(ratio=v / summaries[floor][k], noise_fraction=noise[k],
                                    resolved=not manifest["synthetic"]
                                    and abs(v / summaries[floor][k] - 1) > noise[k])
                            for k, v in summary.items()}
                    rows.append(dict(target=target, queues=q, rw=rw, bs=bs, depth=depth,
                                     metrics=summary, aa_noise_fraction=noise, floors=ratios))
    return dict(status="SYNTHETIC TEST DATA — NOT MEASUREMENTS" if manifest["synthetic"]
                else "OPERATOR RECEIPTS — HARDWARE SETUP REQUIRES REVIEW",
                plan_sha256=manifest["plan_sha256"], fio_sha256=hashes, cells=rows)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    make_plan = sub.add_parser("plan", help="print proposed commands without executing them")
    make_plan.add_argument("config", type=Path)
    access = sub.add_parser("preflight", help="check ublk permissions using metadata only")
    access.add_argument("char_devices", nargs="+")
    report = sub.add_parser("report", help="validate and summarize external fio receipts")
    report.add_argument("plan", type=Path)
    report.add_argument("manifest", type=Path)
    args = parser.parse_args()
    try:
        if args.command == "plan":
            result = plan(json.loads(args.config.read_text()))
        elif args.command == "preflight":
            check_access(args.char_devices)
            result = dict(access="passed", status="NOT A BENCHMARK; hardware setup still requires review")
        else:
            result = analyze(json.loads(args.plan.read_text()), json.loads(args.manifest.read_text()),
                             args.manifest.parent)
        print(json.dumps(result, indent=2, allow_nan=False))
    except (OSError, ValueError, KeyError, TypeError) as err:
        print(f"refused: {err}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
