#!/usr/bin/env python3
"""Build explicitly synthetic receipts to exercise the offline report, never fio."""
import argparse
import copy
import json
from pathlib import Path

from raw_floor import SIZE, canonical, digest, plan


def build(root, config, seed):
    root.mkdir(parents=True, exist_ok=True)
    p = plan(config)
    (root / "plan.json").write_bytes(canonical(p))
    host = dict(hostname="forge2-vm", size_bytes=SIZE, uid=1000, precondition_passed=True,
                queue_cpus=config["queue_cpus"], fio_cpus=config["fio_cpus"],
                isolated_cpus=config["queue_cpus"] + config["fio_cpus"],
                description="SYNTHETIC; no host inspection or benchmark was performed")
    host_data = canonical(host)
    (root / "host.json").write_bytes(host_data)
    manifest = dict(synthetic=True, plan_sha256=digest(canonical(p)), host_receipt="host.json",
                    host_sha256=digest(host_data), runs=[])
    for index, run in enumerate(p["runs"]):
        doc = copy.deepcopy(seed)
        job = doc["jobs"][0]
        job["jobname"], job["job options"] = run["id"], run["options"]
        # Known A/A drift (10%) and repeat spread; comparison differences range
        # from unresolved (5%) to resolved (2x) before the synthetic veto.
        factor = (1.1 if run["phase"] == "aa-b" else 1) * (1 + run["repeat"] / 100)
        if run["phase"] == "compare":
            factor *= {"brd": 1, "zram": 1.05, "go-ublk": .5, "lib-ublk": .9}[run["target"]]
        for direction in ("read", "write"):
            job[direction]["iops"] *= factor
            for key in job[direction]["lat_ns"]["percentile"]:
                job[direction]["lat_ns"]["percentile"][key] /= factor
        data = canonical(doc)
        filename = f"{run['id']}.json"
        (root / filename).write_bytes(data)
        log = f"SYNTHETIC command receipt for {run['id']}; NO COMMAND EXECUTED\n".encode()
        logname = f"{run['id']}.txt"
        (root / logname).write_bytes(log)
        manifest["runs"].append(dict(id=run["id"], fio=filename, sha256=digest(data),
                                     log=logname, log_sha256=digest(log), argv=run["argv"],
                                     started_ns=index * 40_000_000_000 + 1,
                                     finished_ns=index * 40_000_000_000 + 35_000_000_000,
                                     exit_code=0))
    (root / "manifest.json").write_bytes(canonical(manifest))
    return p, manifest


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("out", type=Path)
    args = parser.parse_args()
    here = Path(__file__).resolve().parent
    p, manifest = build(args.out, json.loads((here / "topology.example.json").read_text()),
                        json.loads((here / "fio.synthetic.json").read_text()))
    print(f"SYNTHETIC ONLY: {len(p['runs'])} parser receipts written to {args.out}")
