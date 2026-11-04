#!/usr/bin/env python3
"""Check shell examples against complete lines in the pinned example source."""
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parent.parent
SHELL_FENCE = re.compile(r'^```(?:sh|bash|shell)\s*\n(.*?)^```\s*$', re.M | re.S)


def check_examples(page, examples):
    source_lines = examples.splitlines()
    for block in SHELL_FENCE.findall(page.read_text()):
        lines = block.strip().splitlines()
        if not lines or not any(source_lines[i:i + len(lines)] == lines
                                for i in range(len(source_lines))):
            raise ValueError(f'{page}: command not found in pinned examples: {block.strip()}')


def main():
    source = ROOT / 'sources/lib-ublk'
    revision = subprocess.check_output(['git', '-C', str(source), 'rev-parse', 'HEAD'], text=True).strip()
    if revision != '6979ffb90f22aaf16d6d52b93adfdc48e5512d41':
        raise SystemExit(f'Unexpected lib-ublk revision: {revision}')
    examples = (source / 'examples/README.md').read_text()
    for page in (ROOT / 'site/content/lib-ublk').glob('*.md'):
        try:
            check_examples(page, examples)
        except ValueError as error:
            raise SystemExit(str(error)) from error
    print('lib-ublk shell examples match pinned source')


if __name__ == '__main__':
    main()
