#!/usr/bin/env python3
"""Run lib-ublk's device-free conformance test with go-ublk as one more row.

lib-ublk is cloned into build/_conformance/ and never written to. Its runner,
fake driver and I/O client are used unchanged; this adds a table row, the build
of go-ublk's RAM server and goublk_shim.zig, which puts that server on the fake.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

GOUBLK = Path(__file__).resolve().parents[2]
NAME = "go-ublk"
ROWS = 9
# Each control breaks the server on purpose; the row must fail like this.
CONTROLS = {"drop-writes": "client FAIL", "ready-twice": "ready:", "wrong-geometry": "geometry"}
NOT_MODELLED = re.compile(r"lib-ublk's fake driver has no command (0x[0-9a-f]+)")


def require(condition, message):
    if not condition:
        sys.exit(f"conformance: {message}")


def git(directory, *args):
    return subprocess.check_output(["git", "-C", str(directory), *args], text=True).strip()


def checkout(source, revision, clone):
    """Clone or refresh the scratch copy at the wanted commit. source is only read."""
    head = git(source, "rev-parse", "--verify", f"{revision}^{{commit}}")
    if not (clone / ".git").exists():
        shutil.rmtree(clone, ignore_errors=True)
        subprocess.run(["git", "clone", "-q", "--no-hardlinks", "--no-checkout", str(source), str(clone)], check=True)
    git(clone, "fetch", "-q", str(source), head)
    git(clone, "checkout", "-qf", "--detach", head)
    git(clone, "clean", "-qfdx", "-e", ".zig-cache")
    return head


def load_runner(lib):
    path = lib / "conformance/run.py"
    require(path.is_file(), f"lib-ublk has no {path.relative_to(lib)}")
    sys.path.insert(0, str(path.parent))
    spec = importlib.util.spec_from_file_location("libublk_run", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    for name in ("binding_table", "native_tools", "build_server", "run_native", "main"):
        require(callable(getattr(module, name, None)), f"lib-ublk's run.py has no {name}: update this wrapper")
    return module


def go_server(run, row, payload, env, log, options):
    """Build libgoublkfake.so, then go-ublk's RAM server against it."""
    library = payload / "lib/libgoublkfake.so"
    run.build([env.get("ZIG", "zig"), "build-lib", "-dynamic", "-OReleaseSafe", "-target", "x86_64-linux-gnu",
               "-fPIC", "-fsoname=libgoublkfake.so", "-Isrc", "src/goublk_shim.zig", f"-femit-bin={library}"],
              env, log, stdout=log)
    modules = subprocess.check_output(["go", "env", "GOMODCACHE"], cwd=GOUBLK, text=True).strip()
    linked = f"-X main.defaultDispatch={options.dispatch}"
    if options.control:
        linked += f" -X main.control={options.control}"
    command = ["go", "build", "-C", str(GOUBLK), "-p", "2", "-tags", "conformance", "-ldflags", linked,
               *(["-race"] if options.race else []), "-o", str(payload / "bin" / row["binary"]),
               "./test/conformance/goublk-ram"]
    run.build(command, dict(env, CGO_ENABLED="1", CGO_LDFLAGS=f"-L{library.parent}", CC="cc", GOMODCACHE=modules),
              log, stdout=log)


def add_row(run, options):
    table, build_server = run.binding_table, run.build_server

    def with_go_ublk(*args, **kwargs):
        rows = table(*args, **kwargs)
        require(NAME not in rows and "go" in rows, "unexpected rows in lib-ublk's table")
        rows[NAME] = dict(rows["go"], language=NAME, binary="ublk-goublk-ram", recipe=NAME, native_tools="go,zig,cc")
        count = len(run.native_tools(rows))
        require(count == ROWS, f"expected lib-ublk's 8 rows and {NAME}, got {count} in all")
        return rows

    def build(name, row, work, payload, cache, env, log, zig_ram, drop_writes):
        if name != NAME:
            return build_server(name, row, work, payload, cache, env, log, zig_ram, drop_writes)
        return go_server(run, row, payload, env, log, options)

    run.binding_table, run.build_server = with_go_ublk, build


def report_unmodelled(evidence):
    """Name the control commands go-ublk sent that the fake answers without doing."""
    log = evidence / f"{NAME}.log"
    text = log.read_text(errors="replace") if log.exists() else ""
    for command in sorted(set(NOT_MODELLED.findall(text))):
        print(f"note: lib-ublk's fake driver has no control command {command} and answered 0")


def verdict(evidence, control):
    results = evidence / "results.json"
    require(results.is_file(), "the runner wrote no results")
    rows = {row["binding"]: row for row in json.loads(results.read_text())["bindings"]}
    require(len(rows) == ROWS and NAME in rows, f"results name {sorted(rows)}")
    failed = sorted(name for name, row in rows.items() if row["status"] != "PASS")
    if not control:
        require(not failed, f"rows not passing: {', '.join(failed)}")
        return
    assertion = rows[NAME].get("assertion", "")
    require(failed == [NAME], f"control {control}: rows not passing are {failed}, want only {NAME}")
    require(CONTROLS[control] in assertion, f"control {control}: failed for another reason: {assertion}")
    print(f"PASS control {control}: the {NAME} row failed: {assertion}")


def arguments():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("libublk", type=Path, help="lib-ublk bare repository or checkout")
    parser.add_argument("--evidence", type=Path, help="transcripts (default: build/_conformance/evidence)")
    parser.add_argument("--control", choices=sorted(CONTROLS), help="break go-ublk's server; the row must fail")
    parser.add_argument("--race", action="store_true", help="build go-ublk's server with the race detector")
    parser.add_argument("--dispatch", default="auto", choices=["auto", "inline", "pool", "goroutine", "adaptive"])
    return parser.parse_args()


def main():
    options = arguments()
    require(shutil.which(os.environ.get("ZIG", "zig")), "zig 0.15.2 is not on PATH (or in ZIG)")
    # go ./... skips names starting with "_", so lib-ublk's sources stay out of this module.
    work = GOUBLK / "build/_conformance"
    work.mkdir(parents=True, exist_ok=True)
    clone = work / "lib-ublk"
    head = checkout(options.libublk.resolve(), os.environ.get("LIBUBLK_REV", "main"), clone)
    print(f"lib-ublk head {head}", flush=True)
    # The table TestABIMatchesLibUblk compares against must be this lib-ublk's.
    subprocess.run([sys.executable, "-B", str(GOUBLK / "scripts/libublk-abi.py"), "--check", str(clone)], check=True)
    shutil.copyfile(GOUBLK / "test/conformance/goublk_shim.zig", clone / "src/goublk_shim.zig")
    evidence = (options.evidence or work / ("control-" + options.control if options.control else "evidence")).resolve()
    (evidence / "results.json").unlink(missing_ok=True)
    (evidence / f"{NAME}.log").unlink(missing_ok=True)
    run = load_runner(clone)
    add_row(run, options)
    sys.argv = [sys.argv[0], "--device-free", "--scratch", str(work / "scratch"), "--evidence", str(evidence)]
    try:
        run.main()
    except SystemExit as stop:
        # The runner exits when a row fails, which is what a control wants.
        if not options.control or not stop.code:
            report_unmodelled(evidence)
            raise
    else:
        require(not options.control, f"control {options.control}: the test passed")
    report_unmodelled(evidence)
    verdict(evidence, options.control)


if __name__ == "__main__":
    main()
