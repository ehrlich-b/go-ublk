#!/usr/bin/env python3
"""Check required routes, exact quickstart bytes and Go discovery on a built site."""
import argparse
from html.parser import HTMLParser
import os
from pathlib import Path
import subprocess
import sys

from quickstart_data import LANGUAGES, PENDING, quickstarts

SITE = Path(__file__).resolve().parent
REQUIRED_PAGES = (
    "/", "/why/", "/quickstart/", "/benchmark/", "/status/",
    "/go-ublk/", "/lib-ublk/", "/lib-ublk/bindings/go/",
    *(f"/quickstart/{slug}/" for slug, _ in LANGUAGES),
)
DENY = (b"nice -n", b".scratch", b"codex", b"forge2")


class Quickstart(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.blocks = {}
        self.notice = None
        self.active = None
        self.text = []
        self.pre_count = 0

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "pre":
            self.pre_count += 1
        if tag == "code" and "data-quickstart-file" in attrs:
            name = attrs["data-quickstart-file"]
            if name in self.blocks or self.active:
                raise ValueError(f"duplicate or nested quickstart file: {name}")
            self.active = (tag, name)
        if tag == "p" and "data-quickstart-pending" in attrs:
            if self.notice is not None or self.active:
                raise ValueError("duplicate or nested quickstart notice")
            self.active = (tag, None)

    def handle_data(self, data):
        if self.active:
            self.text.append(data)

    def handle_endtag(self, tag):
        if self.active and self.active[0] == tag:
            _, name = self.active
            value = "".join(self.text)
            if name is None:
                self.notice = value
            else:
                self.blocks[name] = value.encode("utf-8")
            self.active = None
            self.text.clear()


def check_quickstart(path, files):
    page = Quickstart()
    page.feed(path.read_bytes().decode("utf-8"))
    page.close()
    if page.active:
        raise ValueError("unfinished quickstart markup")
    if not files:
        if page.notice != PENDING or page.pre_count or page.blocks:
            raise ValueError("expected the 0.3.0 notice with no example code")
        return
    expected = {item["path"]: item["source"].encode("utf-8") for item in files}
    if page.blocks.keys() != expected.keys():
        raise ValueError("quickstart file list differs from the lib-ublk tree")
    if page.notice is not None or page.pre_count != len(expected):
        raise ValueError("wrong number of example blocks or unexpected 0.3.0 notice")
    for name, source in expected.items():
        if page.blocks[name] != source:
            raise ValueError(f"quickstart bytes differ: {name}")


def check_site(root, lib):
    for route in REQUIRED_PAGES:
        if not (root / route.strip("/") / "index.html").is_file():
            raise ValueError(f"missing page: {route}")
    for page in quickstarts(lib)["pages"]:
        path = root / "quickstart" / page["slug"] / "index.html"
        try:
            check_quickstart(path, page["files"])
        except ValueError as error:
            raise ValueError(f"{path.relative_to(root)}: {error}") from error
    for path in sorted(root.rglob("*")):
        if path.is_file():
            contents = path.read_bytes().lower()
            for token in DENY:
                if token in contents:
                    raise ValueError(f"{path.relative_to(root)}: forbidden text {token.decode()!r}")
    subprocess.run([sys.executable, "-B", str(SITE / "check-module-path.py"), str(root)], check=True)
    print(f"PASS: {len(REQUIRED_PAGES)} required pages and public copy; "
          f"{len(LANGUAGES)} quickstarts match {lib}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("public", type=Path)
    parser.add_argument("--lib", type=Path, default=os.environ.get("LIB_UBLK_SOURCE") or None,
                        help="root of the lib-ublk checkout (defaults to LIB_UBLK_SOURCE)")
    args = parser.parse_args()
    if args.lib is None:
        parser.error("provide the lib-ublk reference tree with --lib or LIB_UBLK_SOURCE")
    try:
        check_site(args.public, args.lib)
    except (OSError, ValueError) as error:
        raise SystemExit(str(error)) from error
    except subprocess.CalledProcessError as error:
        raise SystemExit(error.returncode) from error


if __name__ == "__main__":
    main()
