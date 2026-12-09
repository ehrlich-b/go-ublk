#!/usr/bin/env python3
"""Generate Hugo data from a lib-ublk checkout and optional release evidence."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess

SITE = Path(__file__).resolve().parent
LANGUAGES = (
    ("c", "C"), ("cpp", "C++"), ("rust", "Rust"), ("zig", "Zig"),
    ("go", "Go (cgo)"), ("python", "Python"), ("node", "Node.js / TypeScript"),
    ("lang", "lang"),
)
PENDING = "This quickstart lands with lib-ublk 0.3.0."
HISTORICAL_REPORT = "/evidence/2026-10-10/ladder-report.md"


def quickstarts(lib):
    root = lib / "examples/quickstart"
    pages = []
    for slug, name in LANGUAGES:
        directories = [root / slug]
        if slug == "node":
            directories.extend((root / "typescript", root / "nodejs"))
        files = []
        for directory in directories:
            for path in sorted(directory.rglob("*")):
                if path.is_symlink():
                    raise ValueError(f"quickstart entries must not be symlinks: {path}")
                if not path.is_file():
                    continue
                data = path.read_bytes()
                source = data.decode("utf-8")
                if "\0" in source:
                    raise ValueError(f"quickstart entries must be text: {path}")
                files.append({
                    "path": path.relative_to(lib).as_posix(),
                    "source": source,
                    "sha256": hashlib.sha256(data).hexdigest(),
                })
        pages.append({"slug": slug, "name": name, "files": files})
    return {"pending": PENDING, "pages": pages}


def revision_date(lib, revision):
    result = subprocess.run(
        ["git", "-C", str(lib), "show", "-s", "--format=%cs", revision],
        text=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=False,
    )
    return result.stdout.strip() if result.returncode == 0 else None


def qualification(lib):
    path = lib / "docs/QUALIFICATION.md"
    if not path.is_file():
        return None
    text = path.read_text(encoding="utf-8")
    revision = re.search(r"Qualified runtime revision: `([a-f0-9]{40})`", text)
    kernel = re.search(r"^Debian ([\w.+-]+) on (\S+) is the qualified kernel", text, re.M)
    bindings = re.findall(r"^\| ([^|]+?) \| (Pass|Fail) \|$", text, re.M)
    if not (revision and kernel and bindings):
        return None
    head = revision[1]
    return {
        "revision": head,
        "date": revision_date(lib, head),
        "kernel": f"Debian {kernel[1]}",
        "arch": kernel[2],
        "bindings_passed": sum(outcome == "Pass" for _, outcome in bindings),
        "bindings_total": len(bindings),
        "bindings": [{"name": name, "outcome": outcome} for name, outcome in bindings],
        "documentation": "https://github.com/ehrlich-b/lib-ublk/blob/main/docs/QUALIFICATION.md",
    }


def status(lib, results, kernels):
    rows = []
    if kernels:
        for item in json.loads(kernels.read_text(encoding="utf-8"))["rows"]:
            row = item["row"]
            cell = Path(item.get("file", "")).parent.name
            distribution = row.get("distribution", "Ubuntu" if cell.startswith("ubuntu-") else "")
            rows.append({
                "distribution": distribution,
                "kernel": row["kernel"],
                "revision": row["head"],
                "bindings_passed": row["bindings_passed"],
                "stages_passed": row["stages_passed"],
                "outcome": row["status"],
                "blockers": row["blockers"],
            })
    conformance = None
    if results:
        report = json.loads(results.read_text(encoding="utf-8"))
        conformance = {
            "kernel": report.get("uname", ""),
            "revision": report.get("identity", {}).get("head", ""),
            "bindings": [
                {"name": name, "outcome": result["guest_ram"]}
                for name, result in report["bindings"].items()
            ],
            "shutdown": [
                {"signal": signal, "outcome": outcome}
                for signal, outcome in report.get("shutdown_under_fio", {}).items()
            ],
        }
    return {"qualified": qualification(lib), "kernels": rows, "conformance": conformance}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--lib", type=Path, required=True)
    parser.add_argument("--results", type=Path, help="guest conformance results.json")
    parser.add_argument("--bench", type=Path, help="new BENCHMARK.md report")
    parser.add_argument("--kernels", type=Path, help="kernel-scope.json")
    args = parser.parse_args()
    if not args.lib.is_dir():
        parser.error(f"lib-ublk tree is not a directory: {args.lib}")
    data = {
        "quickstarts": quickstarts(args.lib),
        "status": status(args.lib, args.results, args.kernels),
        "bench": {
            "historical_report": HISTORICAL_REPORT,
            "report": args.bench.read_text(encoding="utf-8") if args.bench else "",
        },
    }
    for name, value in data.items():
        path = SITE / "data" / f"{name}.json"
        path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(path.relative_to(SITE))


if __name__ == "__main__":
    main()
