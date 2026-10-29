#!/usr/bin/env python3
import json, pathlib, subprocess, tempfile
with tempfile.TemporaryDirectory(prefix='ublk-snapshot-') as tmp:
    subprocess.run(['/usr/local/go/bin/go', 'run', '-p', '2', './examples/ublk-snapshot', '-out', tmp], check=True)
    receipt = json.loads((pathlib.Path(tmp) / 'receipt.json').read_text())
    changed = [[block['index'] for block in comparison['blocks']] for comparison in receipt['comparisons']]
    assert changed == [[7,8,128,2048], [1024,1025,2048], [7,8,128,1024,1025,2048]], changed
    closed = receipt['after_all_views_closed']
    assert closed['live_views'] == 0 and closed['distinct_allocated_page_payload_bytes'] == 0, closed
    print(json.dumps({'changed_blocks': changed, 'after_all_views_closed': closed}))
