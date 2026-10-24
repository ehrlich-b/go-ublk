#!/usr/bin/env python3
"""Offline packet integrity audit; never establishes live qualification.

The unchanged acceptance adapter remains the authority for its format and
pass/blocked semantics. This audit adds confined snapshot reads, input hashes,
stage accounting and an unconditional live HOLD. No artifact is executed.
"""
import argparse
import json
import os
from pathlib import Path
import stat
import sys

import acceptance


def confined_read(path):
    """Pin every directory and leaf without following links or opening devices."""
    path = Path(path).absolute()
    acceptance.require(".." not in path.parts, "traversing evidence path")
    directory = os.open(path.anchor, os.O_RDONLY | os.O_DIRECTORY)
    try:
        for part in path.parts[1:-1]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                            dir_fd=directory)
            os.close(directory)
            directory = child
        metadata = os.stat(path.name, dir_fd=directory, follow_symlinks=False)
        acceptance.require(stat.S_ISREG(metadata.st_mode), "evidence must be a regular file, never a symlink")
        fd = os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                     dir_fd=directory)
        with os.fdopen(fd, "rb") as stream:
            acceptance.require(stat.S_ISREG(os.fstat(stream.fileno()).st_mode),
                               "evidence changed type")
            return stream.read()
    finally:
        os.close(directory)


class SnapshotPacket(acceptance.Packet):
    def __init__(self, path, stage="complete"):
        # The caller selects the packet directory; normalize its ancestors only.
        # Evidence links below this boundary (including the packet) stay forbidden.
        self.root = Path(path).absolute().parent.resolve()
        self.stage = stage
        self.snapshot = {}
        self.data = acceptance.decode(self.regular(self.root / Path(path).name))

    def regular(self, path):
        path = Path(path).absolute()
        acceptance.require(path.is_relative_to(self.root) and ".." not in path.parts,
                           "evidence path must be relative and contained")
        key = str(path.relative_to(self.root))
        if key not in self.snapshot:
            self.snapshot[key] = confined_read(path)
        return self.snapshot[key]

    def bind_references(self):
        visited = set()

        def walk(value):
            if isinstance(value, dict):
                if "path" in value or "sha256" in value:
                    data = self.artifact(value)
                    key = (value["path"], value["sha256"])
                    if key not in visited:
                        visited.add(key)
                        if value["path"].endswith(".json"):
                            walk(acceptance.decode(data))
                else:
                    for child in value.values():
                        walk(child)
            elif isinstance(value, list):
                for child in value:
                    walk(child)

        walk(self.data)


def audit(path):
    result = {"version": 1, "status": "HOLD", "offline": True,
              "qualified": False, "release_complete": False,
              "qualification_reason": "Offline bytes and synthetic controls cannot establish live provenance or qualification.",
              "initial_pair_complete": False, "six_cell_complete": False,
              "format_valid": False, "unsupported": [], "missing": [],
              "audit_sources": {}, "inputs": {}}
    packet = None
    try:
        packet = SnapshotPacket(path)
        result["candidate_commit"] = packet.data.get("candidate_commit")
        here = Path(__file__).resolve().parent
        for name in ("packet_audit.py", "acceptance.py", "report.py"):
            result["audit_sources"][name] = acceptance.sha(confined_read(here / name))
        packet.bind_references()
        # Run both stages on the same immutable in-memory read snapshot.
        complete = packet.check()
        packet.stage = "initial"
        all_runs, all_pairs = packet.data.get("runs"), packet.data.get("pairs")
        projected = (isinstance(all_runs, list) and len(all_runs) == 6
                     and isinstance(all_pairs, list) and len(all_pairs) == 3)
        if projected:
            packet.data = {**packet.data, "runs": all_runs[:2], "pairs": all_pairs[:1]}
        # The final receipt covers the full packet; A4 is checked against that
        # full body above, not against the temporary initial-stage projection.
        initial = packet.check()
        if projected:
            initial["checks"][-1] = complete["checks"][-1]
        result["stages"] = {"initial": initial, "complete": complete}
        okay = lambda rows: all(r["status"] == "evidence-complete" for r in rows["checks"])
        result["initial_pair_complete"] = okay(initial)
        result["six_cell_complete"] = okay(complete)
        result["format_valid"] = okay(complete) or (len(all_runs or []) == 2 and okay(initial))
        selected = complete if result["six_cell_complete"] else initial
        result["unsupported"] = next((r["unsupported"] for r in selected["checks"]
                                       if r["id"] == "A2" and r["status"] == "evidence-complete"), [])
        result["missing"] = [r for r in complete["checks"] if r["status"] == "blocked"]
    except (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError, RecursionError) as error:
        result["missing"].append({"status": "blocked", "reason": str(error)})
    if packet is not None:
        result["inputs"] = {name: acceptance.sha(data) for name, data in sorted(packet.snapshot.items())}
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--packet", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--offline", action="store_true", required=True)
    args = parser.parse_args(argv)
    result = audit(args.packet)
    # Exclusive creation preserves inputs and previous reports. Keep generated
    # reports outside the source checkout, just like the original adapter.
    repo = Path(__file__).resolve().parents[2]
    try:
        acceptance.require(not args.out.resolve().is_relative_to(repo), "write audit outside checkout")
        with args.out.open("x") as stream:
            stream.write(json.dumps(result, indent=2) + "\n")
    except (OSError, ValueError) as error:
        print(json.dumps({"status": "HOLD", "reason": str(error)}))
        return 2
    print(json.dumps(result, indent=2))
    return 2


if __name__ == "__main__":
    sys.exit(main())
