#!/usr/bin/env python3
"""Boot the modes payload in an unprivileged, disposable QEMU guest.

Prepare userland.cpio and extracted kernels using the matrix tools, then run
build-modes.sh with MATRIX_HOME pointing at the same directory. All outputs
are written to --out; the host never accesses ublk devices or kernel modules.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import socket
import subprocess
import time


def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--matrix-home', type=Path, required=True)
    p.add_argument('--kernel', required=True)
    p.add_argument('--out', type=Path, required=True)
    p.add_argument('--qemu', default='qemu-system-x86_64')
    p.add_argument('--seconds', type=int, default=3)
    p.add_argument('--blocks', type=int, default=2)
    p.add_argument('--timeout', type=int, default=1200)
    p.add_argument('--proof-only', action='store_true')
    a = p.parse_args()
    if os.geteuid() == 0 or socket.gethostname() == 'forge':
        p.error('requires an unprivileged host process on a host other than forge')
    if min(a.seconds, a.blocks, a.timeout) < 1:
        p.error('seconds, blocks and timeout must be positive')
    home = a.matrix_home.resolve()
    out = a.out.resolve()
    out.mkdir(parents=True, exist_ok=True)
    # Refuse to overwrite an earlier experiment, including a failed one.
    launch_path = out / 'launch.json'
    if launch_path.exists():
        p.error(f'experiment already exists: {out}')
    k = home / 'cache/kernels' / a.kernel
    inputs = [k/'vmlinuz', k/'modules.cpio', k/'kinfo.json', k/'fetch.json',
              home/'build/userland.cpio', home/'build/modes.cpio']
    hashes = {str(f.relative_to(home)): sha(f) for f in inputs}
    initrd = out/'initrd.cpio'
    with initrd.open('xb') as dest:
        for f in [inputs[4], inputs[5], inputs[1]]:
            with f.open('rb') as src:
                for chunk in iter(lambda: src.read(1 << 20), b''):
                    dest.write(chunk)
    append = ('console=ttyS0,115200 panic=-1 random.trust_cpu=on rdinit=/init '
              f'goublk.modes=1 goublk.modes_seconds={a.seconds} goublk.modes_blocks={a.blocks}')
    if a.proof_only:
        append += ' goublk.modes_proof=1'
    command = ['nice', '-n', '10', *shlex.split(a.qemu), '-accel', 'kvm', '-cpu', 'host',
               '-m', '2048', '-smp', '2', '-nodefaults', '-no-user-config', '-display', 'none',
               '-no-reboot', '-kernel', str(k/'vmlinuz'), '-initrd', str(initrd),
               '-append', append, '-serial', f'file:{out}/console.log',
               '-serial', f'file:{out}/results.log']
    repo = Path(__file__).resolve().parents[2]
    sources = ['test/matrix/cmd/ublk-modes/main.go', 'test/matrix/cmd/ublk-probe/main.go',
               'test/matrix/modes/run', 'test/matrix/build-modes.sh', 'test/matrix/guest/init']
    record = dict(host=socket.gethostname(), uid=os.geteuid(), command=command,
                  kernel=json.loads((k/'kinfo.json').read_text()), input_sha256=hashes,
                  source_sha256={f: sha(repo/f) for f in sources},
                  payload_commit=(home/'build/modes/payload/COMMIT').read_text().strip(),
                  host_load_start=os.getloadavg(), started_unix=time.time())
    launch_path.write_text(json.dumps(record, indent=2)+'\n')
    with (out/'qemu.log').open('xb') as log:
        try:
            result = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, timeout=a.timeout)
            rc = result.returncode
        except subprocess.TimeoutExpired:
            rc = 124
    record.update(returncode=rc, wall_s=time.time()-record['started_unix'], host_load_end=os.getloadavg())
    (out/'exit.json').write_text(json.dumps(record, indent=2)+'\n')
    print(json.dumps(dict(out=str(out), returncode=rc, wall_s=record['wall_s'])))
    # QEMU can exit 0 when the guest test failed. Validate the serial contract.
    records = [json.loads(s) for s in (out/'results.log').read_text().splitlines()]
    finished = [r['data'] for r in records if r.get('kind') == 'finished']
    if rc or finished != [{'ok': True}]:
        raise SystemExit(f'guest did not pass: rc={rc}, finished={finished}')


if __name__ == '__main__':
    main()
