#!/usr/bin/env python3
"""Check the local references in the roadmap's current release checklist."""
import re
import unittest
from pathlib import Path
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parents[2]
LINK = re.compile(r'\[[^\]]+\]\(([^)]+)\)')


def check_links(text, root):
    links = LINK.findall(text)
    if not links:
        raise ValueError('no references selected')
    for link in links:
        name, _, anchor = link.partition('#')
        target = root / unquote(name)
        if not target.is_file():
            raise ValueError('missing reference: ' + link)
        if anchor:
            headings = re.findall(r'^#{1,6}\s+(.+?)\s*#*$', target.read_text(), re.M)
            slugs = [re.sub(r'[^\w -]', '', h.lower()).replace(' ', '-') for h in headings]
            if anchor not in slugs:
                raise ValueError('missing anchor: ' + link)
    return len(links)


class CurrentMapTest(unittest.TestCase):
    def test_current_references(self):
        todo = (ROOT / 'TODO.md').read_text()
        current = todo.split('## Current Status:', 1)[1].split('## Critical Bugs', 1)[0]
        phase3 = todo.split('### Phase 3 —', 1)[1].split('### Phase 4 —', 1)[0]
        self.assertGreaterEqual(check_links(current + phase3, ROOT), 8)

    def test_recovery_apis_exist(self):
        todo = (ROOT / 'TODO.md').read_text()
        phase3 = todo.split('### Phase 3 —', 1)[1].split('### Phase 4 —', 1)[0]
        source = (ROOT / 'recover.go').read_text()
        self.assertIn('[`Recover`](recover.go)', phase3)
        self.assertIn('[`Device.Detach`](recover.go)', phase3)
        self.assertNotIn('`RecoverContext`', phase3)
        self.assertRegex(source, r'(?m)^func Recover\(')
        self.assertRegex(source, r'(?m)^func \(d \*Device\) Detach\(')

    def test_broken_reference_rejected(self):
        with self.assertRaisesRegex(ValueError, 'missing anchor'):
            check_links('[broken](README.md#no-such-anchor)', ROOT)

    def test_empty_selection_rejected(self):
        with self.assertRaisesRegex(ValueError, 'no references'):
            check_links('no links', ROOT)


if __name__ == '__main__':
    unittest.main(verbosity=2)
