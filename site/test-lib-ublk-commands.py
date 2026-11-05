#!/usr/bin/env python3
"""Regression tests for source-pinned shell examples."""
import importlib.util
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location('checker', Path(__file__).with_name('check-lib-ublk-commands.py'))
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)


class CommandChecks(unittest.TestCase):
    def test_fixture_rejects_modified_contents(self):
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory) / 'examples.md'
            fixture.write_text('modified\n')
            with self.assertRaisesRegex(ValueError, 'digest mismatch'):
                checker.load_examples(fixture)
        self.assertTrue(checker.load_examples(checker.FIXTURE))

    def test_shell_fences_require_complete_source_lines(self):
        source = '```sh\nrun --seconds 10\nsecond command\n```\n'
        with tempfile.TemporaryDirectory() as directory:
            page = Path(directory) / 'page.md'
            for language in ('sh', 'bash', 'shell'):
                for command, valid in [('run --seconds 10', True),
                                       ('run --seconds 10\nsecond command', True),
                                       ('run --seconds 1', False),
                                       ('invented command', False)]:
                    with self.subTest(language=language, command=command):
                        page.write_text(f'```{language}\n{command}\n```\n')
                        if valid:
                            checker.check_examples(page, source)
                        else:
                            with self.assertRaises(ValueError):
                                checker.check_examples(page, source)


if __name__ == '__main__':
    unittest.main()
