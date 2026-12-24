#!/usr/bin/env python3
"""Capture what the site says about the world outside this repository.

Writes site/claims-evidence.json from Launchpad, Debian, the Go module index and
proxy, and GitHub. check-claims.py reads its facts from that file, so it stays
offline and repeatable; run this (it needs the network) to refresh the capture,
then check what changed against the pages.
"""
import datetime
import json
from pathlib import Path
import re
import urllib.error
import urllib.request

OUT = Path(__file__).resolve().with_name("claims-evidence.json")
LAUNCHPAD = ("https://api.launchpad.net/1.0/ubuntu/+archive/primary?ws.op=getPublishedSources"
             "&source_name={}&exact_match=true&order_by_date=true&ws.size=75"
             "&distro_series=https://api.launchpad.net/1.0/ubuntu/noble")
# name in the capture: (source package, version prefix)
UBUNTU = {
    "hwe70_first": ("linux-hwe-7.0", "7.0.0-28."),
    "hwe70_cve_fixes": ("linux-hwe-7.0", "7.0.0-42."),
    "hwe70_newest": ("linux-hwe-7.0", None),
    "hwe617_fixed": ("linux-hwe-6.17", "6.17.0-42."),
    "azure617_fixed": ("linux-azure-6.17", "6.17.0-1021."),
    "azure617_newest": ("linux-azure-6.17", None),
}
CHANGELOG = ("https://changelogs.ubuntu.com/changelogs/pool/main/l/linux-hwe-7.0/"
             "linux-hwe-7.0_{}/changelog")
MADISON = "https://api.ftp-master.debian.org/madison?package=linux&suite=trixie-backports&f=json"
INDEX = "https://index.golang.org/index?since=2026-11-11T02:53:00Z&limit=200"
EBLK = "https://proxy.golang.org/github.com/e2b-dev/ublk-go/@latest"
LIB = "https://github.com/ehrlich-b/lib-ublk"
WSL = "https://api.github.com/repos/microsoft/WSL2-Linux-Kernel/releases/latest"
WSL_CONFIG = "https://raw.githubusercontent.com/microsoft/WSL2-Linux-Kernel/{}/{}"


def fetch(url):
    request = urllib.request.Request(url, headers={"User-Agent": "docs-claim-check"})
    with urllib.request.urlopen(request, timeout=120) as response:
        return response.read().decode("utf-8", "replace")


def updates(source):
    """Versions that reached noble-updates, newest first, with their dates."""
    entries = json.loads(fetch(LAUNCHPAD.format(source)))["entries"]
    return [(e["source_package_version"], e["date_published"][:10])
            for e in entries if e["pocket"] == "Updates" and e["date_published"]]


def main():
    today = datetime.date.today().isoformat()
    ubuntu, listed = {}, {}
    for name, (source, prefix) in UBUNTU.items():
        listed.setdefault(source, updates(source))
        version, date = next(e for e in listed[source] if prefix is None or e[0].startswith(prefix))
        ubuntu[name] = {"source_package": source, "version": version, "noble_updates": date}

    newest = ubuntu["hwe70_newest"]["version"]
    changelog, version, first = fetch(CHANGELOG.format(newest)), None, {}
    subjects = {"force_abort": "clear force_abort in ublk_queue_reset_io_flags",
                "vm_maywrite": "clear VM_MAYWRITE on read-only ublk char device",
                "dev_info": "reset kernel-owned dev_info fields",
                "fallback_task_work": "issue uring_cmd from fallback task work",
                "cancel_cmd_uaf": "use-after-free in ublk_cancel_cmd"}
    for line in changelog.splitlines():
        header = re.match(r"linux-hwe-7\.0 \(([^)]+)\)", line)
        if header:
            version = header[1]
        for name, subject in subjects.items():
            if subject in line:
                first[name] = version  # newest first, so the last match is the oldest
    absent = sorted(set(subjects) - set(first))

    backports = [v for package in json.loads(fetch(MADISON))
                 for suites in package.values() for suite in suites.values() for v in suite]
    # The query also returns other suites' uploads, so keep trixie's backports.
    newest_backport = max((v for v in backports if "~bpo13" in v),
                          key=lambda v: [int(n) for n in re.findall(r"\d+", v)])
    listing = next(line for line in fetch(INDEX).splitlines()
                   if '"ublk.ehrlich.dev/go-ublk","Version":"v0.3.0"' in line)
    try:
        fetch(LIB)
        lib_status = 200
    except urllib.error.HTTPError as error:
        lib_status = error.code

    wsl_tag = json.loads(fetch(WSL))["tag_name"]
    wsl_ublk = {}
    for arch, path in (("x86_64", "arch/x86/configs/config-wsl"),
                       ("arm64", "arch/arm64/configs/config-wsl-arm64")):
        wsl_ublk[arch] = next(line for line in fetch(WSL_CONFIG.format(wsl_tag, path)).splitlines()
                              if re.search(r"CONFIG_BLK_DEV_UBLK\b", line))

    OUT.write_text(json.dumps({
        "fetched": today,
        "ubuntu": {"query": LAUNCHPAD, **ubuntu},
        "hwe70_changelog": {"url": CHANGELOG.format(newest), "through": newest,
                            "first_version_with": first, "absent": absent},
        "debian": {"url": MADISON, "trixie_backports_newest": newest_backport},
        "module_index": {"url": INDEX, "line": listing,
                         "date": json.loads(listing)["Timestamp"][:10]},
        "e2b_ublk_go": {"url": EBLK, "latest": json.loads(fetch(EBLK))["Version"]},
        "wsl2": {"url": WSL, "latest_release": wsl_tag, "config": wsl_ublk},
        "lib_ublk": {"url": LIB, "http_status": lib_status},
    }, indent=2) + "\n")
    print(f"wrote {OUT}")


if __name__ == "__main__":
    main()
