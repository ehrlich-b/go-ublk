#!/usr/bin/env python3
"""An explicit failing gate until an owned-device guest runner is supplied."""
import sys

print('INCOMPLETE: no disposable local guest runner or end-to-end transcript is configured.')
print('Required: own scratch file/device, verified write/read, observed FLUSH, failure cleanup and teardown.')
print('Device-free execution stops here; no control device, guest, module or block device is touched.')
print('See site/content/learn/walkthrough.md for the handoff requirements.')
sys.exit(2)
