#!/usr/bin/env python3
"""Exercise the release shell block and notes extraction without publishing."""

import os
from pathlib import Path
import re
import subprocess
import textwrap
import unittest


ROOT = Path(__file__).resolve().parent.parent


class ReleaseWorkflowTests(unittest.TestCase):
    def release_args(self, tag):
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        step = workflow.split("      - name: Publish release\n", 1)[1]
        block = re.search(r"^        run: \|\n((?:          [^\n]*\n?)+)", step, re.M)
        self.assertIsNotNone(block, "missing publication shell block")
        script = textwrap.dedent(block[1])
        self.assertEqual(script.count("gh release create "), 1)
        # Replace the publication command before execution. No gh executable,
        # GitHub token, credentials or network connection is used by this test.
        script = script.replace("gh release create ", "record_release ")
        script = 'record_release() { printf "%s\\n" "$@"; }\n' + script
        result = subprocess.run(
            ["bash", "-e", "-u", "-o", "pipefail", "-c", script],
            cwd=ROOT,
            env={**os.environ, "GITHUB_REF_NAME": tag},
            text=True,
            capture_output=True,
            check=True,
        )
        return result.stdout.splitlines()

    def notes(self, tag):
        return subprocess.run(
            ["bash", "scripts/release-notes.sh", tag],
            cwd=ROOT,
            text=True,
            capture_output=True,
            check=True,
        ).stdout

    def test_prerelease_classification_preserves_tag_and_verification(self):
        for tag, prerelease in (
            ("v0.3.0", False),
            ("v0.3.0-rc.1", True),
            ("v0.3.0-beta.2", True),
            ("v0.3.0-alpha.1+build.5", True),
            ("v0.3.0+build-with-hyphens", False),
        ):
            with self.subTest(tag=tag):
                args = self.release_args(tag)
                self.assertEqual(args[0], tag)
                self.assertEqual(args[args.index("--title") + 1], tag)
                self.assertIn("--verify-tag", args)
                self.assertEqual(args[args.index("--notes-file") + 1], "notes.md")
                self.assertEqual("--prerelease" in args, prerelease)
                self.assertEqual("--latest=false" in args, prerelease)

    def test_prereleases_use_base_changelog(self):
        stable = self.notes("v0.3.0")
        self.assertIn("Changes since v0.2.0.", stable)
        self.assertIn("### Correctness and lifecycle", stable)
        for tag in ("v0.3.0-rc.1", "v0.3.0-beta.2", "v0.3.0-alpha.1+build.5"):
            with self.subTest(tag=tag):
                self.assertEqual(self.notes(tag), stable)

    def test_historical_notes_fall_back_without_adjacent_sections(self):
        notes = self.notes("v0.2.0")
        self.assertIn("A new I/O engine", notes)
        self.assertNotIn("Initial release:", notes)
        self.assertNotIn("Changes since v0.2.0.", notes)
        self.assertNotIn("](/", notes)

    def test_missing_version_has_no_notes(self):
        self.assertEqual(self.notes("v0.99.0"), "")
        self.assertEqual(self.notes("v0x3x0"), "")


if __name__ == "__main__":
    unittest.main()
