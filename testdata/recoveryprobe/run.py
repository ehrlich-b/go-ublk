#!/usr/bin/env python3
"""Run public Recover with the real Controller and a private fake ring."""
import json, os, pathlib, subprocess, sys, tempfile
root = pathlib.Path(__file__).resolve().parents[2]
fixtures = root / 'testdata/recoveryprobe'
with tempfile.TemporaryDirectory(prefix='recovery-overlay-') as tmp:
    replacements = {str(root / 'internal/ctrl/independent_review_export.go'): str(fixtures / 'export.go'), str(root / 'independent_review_test.go'): str(fixtures / 'independent_test.go')}
    if len(sys.argv) > 1:
        mode = sys.argv[1]
        original = subprocess.check_output(['git', 'show', '2d3f623121d239ff90f29ff4bfdd0481c52885ae:internal/ctrl/control.go'], cwd=root, text=True)
        if mode == 'base':
            source = original
        elif mode == 'mutant':
            source = (root / 'internal/ctrl/control.go').read_text().replace('quarantinedSlots.slots = append(quarantinedSlots.slots, s)', '_ = s.close()')
        else:
            raise SystemExit('unknown mode')
        sourcefile = pathlib.Path(tmp) / 'control.go'
        sourcefile.write_text(source)
        replacements[str(root / 'internal/ctrl/control.go')] = str(sourcefile)
    overlay = pathlib.Path(tmp) / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': replacements}))
    cmd = ['/usr/local/go/bin/go', 'test', '-race', '-overlay', str(overlay), '-p', '2', '-count=1', '-timeout', '30s', '-run', '^TestIndependentRecovery', '-v', '.']
    print('cwd:', root, '\nargv:', repr(cmd), flush=True)
    sys.exit(subprocess.call(cmd, cwd=root, env=os.environ.copy()))
