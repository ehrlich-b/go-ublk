#!/usr/bin/env python3
"""Verify Go discovery metadata and visible GitLab links in built site HTML."""
from html.parser import HTMLParser
from pathlib import Path
import sys

MODULE = "ublk.ehrlich.dev/go-ublk"
REPO = "https://gitlab.com/ehrlich-b/go-ublk"
SOURCE = f"{MODULE} {REPO} {REPO}/-/tree/main{{/dir}} {REPO}/-/blob/main{{/dir}}/{{file}}#L{{line}}"


class Page(HTMLParser):
    def __init__(self):
        super().__init__()
        self.head = False
        self.raw_seen = False
        self.imports = []
        self.sources = []
        self.link = None
        self.gitlab_visible = False

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "head":
            self.head = True
        if self.head and tag in {"script", "style"}:
            self.raw_seen = True
        if tag == "meta" and attrs.get("name") in {"go-import", "go-source"}:
            name = attrs["name"]
            assert self.head and not self.raw_seen, f"{name} must precede raw script/style in head"
            values = self.imports if name == "go-import" else self.sources
            values.append(attrs.get("content"))
        if tag == "a":
            self.link = attrs.get("href")

    def handle_endtag(self, tag):
        if tag == "head":
            self.head = False
        if tag == "a":
            self.link = None

    def handle_data(self, data):
        if self.link == REPO and data.strip() == "GitLab":
            self.gitlab_visible = True


def main():
    root = Path(sys.argv[1] if len(sys.argv) > 1 else "site/public")
    paths = sorted(root.rglob("*.html"))
    assert (root / "go-ublk/index.html") in paths, "missing module root page"
    checked = 0
    for path in paths:
        page = Page()
        page.feed(path.read_text())
        relative = path.relative_to(root)
        expected = [f"{MODULE} git {REPO}.git"] if relative.parts[0] == "go-ublk" else []
        assert page.imports == expected, f"{relative}: wrong go-import metadata {page.imports}"
        expected_sources = [SOURCE] if expected else []
        assert page.sources == expected_sources, f"{relative}: wrong go-source metadata {page.sources}"
        assert page.gitlab_visible, f"{relative}: no visible GitLab source link"
        checked += bool(expected)
    assert checked > 1, "missing descendant discovery coverage"
    print(f"PASS: {checked} module pages, {len(paths)} pages with visible GitLab source links")


if __name__ == "__main__":
    main()
