#!/usr/bin/env python3
"""Check shell examples against the pinned lib-ublk example source."""
from pathlib import Path
import re
import subprocess

root = Path(__file__).resolve().parent.parent
source = root / 'sources/lib-ublk'
revision = subprocess.check_output(['git', '-C', str(source), 'rev-parse', 'HEAD'], text=True).strip()
assert revision == '6979ffb90f22aaf16d6d52b93adfdc48e5512d41', revision
examples = (source / 'examples/README.md').read_text()
for page in (root / 'site/content/lib-ublk').glob('*.md'):
    for block in re.findall(r'```sh\n(.*?)\n```', page.read_text(), re.S):
        if block not in examples:
            raise SystemExit(f'{page}: command not found in pinned examples: {block}')
print('lib-ublk shell examples match pinned source')
