#!/usr/bin/env python3
"""Run bounded crash/replay cycles in disposable QEMU guests, without host root."""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import time

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
SOURCE = 'bf7b7b1703d77c5475066676ba36556cde72424a'
LIMITATION = 'A guest reset is not host power-loss proof; physical host caches remain intact.'


def sha(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def command(*args):
    return subprocess.check_output(args, text=True, cwd=REPO).strip()


def pack(out, root):
    command('python3', str(HERE.parent/'mkcpio.py'), str(out), str(root))


def build(work):
    payload = work/'overlay/payload'
    (payload/'bin').mkdir(parents=True)
    (payload/'durability').mkdir()
    env = dict(os.environ, CGO_ENABLED='0', GOOS='linux', GOARCH='amd64')
    for name, pkg in [('ublk-loop', './examples/ublk-loop'), ('crash', './test/crash')]:
        subprocess.run(['go', 'build', '-p', '2', '-trimpath', '-ldflags=-s -w',
                        '-o', str(payload/'bin'/name), pkg],
                       cwd=REPO, env=env, check=True)
    shutil.copy2(HERE/'init', work/'overlay/init')
    (work/'overlay/init').chmod(0o755)
    for src in [HERE/'guest.py', REPO/'test/durability/witness_replay.py']:
        shutil.copy2(src, payload/'durability'/src.name)
    pack(work/'payload.cpio', work/'overlay')
    return payload


def boot(args, kernel, work, case, phase, disk, packet=None, generation=None):
    folder = work/case/phase
    folder.mkdir(parents=True)
    overlay = folder/'external-root'
    (overlay/'external').mkdir(parents=True)
    if packet is not None:
        (overlay/'external/witness.json').write_text(json.dumps(packet))
        (overlay/'external/generation').write_text(str(generation)+'\n')
    pack(folder/'external.cpio', overlay)
    initrd = folder/'initrd.cpio'
    with initrd.open('wb') as dest:
        for src in [args.matrix_home/'build/userland.cpio', kernel/'modules.cpio',
                    work/'payload.cpio', folder/'external.cpio']:
            with src.open('rb') as f:
                shutil.copyfileobj(f, dest)
    mode, cycle = case.split('/')[-2:]
    append = (f'console=ttyS0,115200 panic=-1 rdinit=/init random.trust_cpu=on '
              f'goublk.durability=1 goublk.phase={phase} goublk.mode={mode} '
              f'goublk.cycle={int(cycle)} goublk.source={SOURCE} goublk.candidate={args.head}')
    sockpath = folder/'serial.sock'
    if len(str(sockpath)) >= 104:
        # Linux Unix sockets have a short path limit. Use a short scratch path
        # under the same work directory; never a shared /tmp name.
        sockpath = work/('s'+hashlib.sha256((case+phase).encode()).hexdigest()[:8])
    assert len(str(sockpath)) < 104, 'choose a shorter work directory'
    qemu = [args.qemu, '-accel', 'kvm', '-cpu', 'host', '-m', str(args.mem), '-smp', '2',
            '-nodefaults', '-no-user-config', '-display', 'none', '-no-reboot',
            '-kernel', str(kernel/'vmlinuz'), '-initrd', str(initrd), '-append', append,
            '-drive', f'file={disk},format=raw,if=virtio,cache=none',
            '-serial', f'file:{folder}/console.log',
            '-serial', f'unix:{sockpath},server=on,wait=on']
    (folder/'command.json').write_text(json.dumps(qemu, indent=2)+'\n')
    with (folder/'qemu.log').open('wb') as log:
        proc = subprocess.Popen(qemu, stdout=log, stderr=subprocess.STDOUT)
    conn = socket.socket(socket.AF_UNIX)
    conn.settimeout(args.timeout)
    deadline = time.monotonic() + args.timeout
    stream = None
    try:
        while True:
            try:
                conn.connect(str(sockpath))
                break
            except (FileNotFoundError, ConnectionRefusedError):
                if proc.poll() is not None or time.monotonic() > deadline:
                    raise RuntimeError('QEMU failed before serial connection')
                time.sleep(.05)
        messages = []
        stream = conn.makefile('rb')
        with (folder/'receipts.jsonl').open('wb', buffering=0) as receipt:
            while True:
                conn.settimeout(max(.1, deadline - time.monotonic()))
                if time.monotonic() >= deadline:
                    raise TimeoutError('guest wall-clock deadline exceeded')
                line = stream.readline()
                if not line:
                    raise RuntimeError('guest exited without its terminal receipt')
                value = json.loads(line)
                receipt.write(line)
                os.fsync(receipt.fileno())  # Receipt precedes ACK or SIGKILL.
                messages.append(value)
                if value.get('kind') == 'error':
                    raise RuntimeError(value['error'])
                if value.get('kind') == 'armed':
                    assert phase == 'write'
                    received_ns = time.time_ns()
                    proc.kill()
                    assert proc.wait(timeout=15) == -9
                    return messages, dict(signal='SIGKILL', returncode=-9,
                                          durable_receipt_ns=received_ns,
                                          killed_ns=time.time_ns(),
                                          disk_sha256_after_kill=sha(disk))
                conn.sendall(b'OK\n')
                if value.get('kind') == 'recovered':
                    assert phase == 'recover'
                    rc = proc.wait(timeout=30)
                    assert rc == 0, f'recovery QEMU exit {rc}'
                    return messages, dict(returncode=rc)
    finally:
        if stream is not None:
            stream.close()
        conn.close()
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=15)
        # Distinct sockets for each boot let us retain all scratch as well.


def successful(result):
    return (result['replay']['rc'] == 0 and result['replay']['result']['replay'] == 'PASS'
            and result['crash_rc'] == 0 and all(
                c['replay']['rc'] == 1 and
                c['replay']['result'].get('reason') == 'RECOVERY_DATA_MISMATCH' and
                c['crash_rc'] == 1 for c in result['controls'].values())
            and set(result['controls']) == {'lost', 'torn'})


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--matrix-home', type=Path, required=True)
    ap.add_argument('--qemu', required=True)
    ap.add_argument('--work', type=Path, required=True)
    ap.add_argument('--out', type=Path, required=True)
    ap.add_argument('--kernel', action='append', required=True)
    ap.add_argument('--cycles', type=int, default=10)
    ap.add_argument('--timeout', type=float, default=120)
    ap.add_argument('--mem', type=int, default=4096, help='guest memory in MiB (minimum 2048)')
    args = ap.parse_args()
    assert os.geteuid() != 0, 'host root is forbidden'
    assert socket.gethostname() != 'forge', 'kernel tests require a suitable host'
    assert 1 <= args.cycles <= 10
    assert args.timeout > 0
    assert args.mem >= 2048, 'leave room for kernel early reservations and initramfs'
    assert not command('git', 'status', '--porcelain', '--untracked-files=all'), 'commit first'
    subprocess.run(['git', 'merge-base', '--is-ancestor', SOURCE, 'HEAD'], cwd=REPO, check=True)
    for name in ['matrix_home', 'work', 'out']:
        path = getattr(args, name).resolve()
        assert not path.is_relative_to(REPO), 'keep artifacts outside the checkout'
        setattr(args, name, path)
    args.work.mkdir(parents=True, exist_ok=False)
    args.out.mkdir(parents=True, exist_ok=False)
    args.head = command('git', 'rev-parse', 'HEAD')
    payload = build(args.work)
    binary = payload/'bin/ublk-loop'
    for name in ['ublk-loop', 'crash']:
        with (payload/'bin'/name).open('rb') as f, gzip.open(args.out/(name+'.gz'), 'wb') as g:
            shutil.copyfileobj(f, g)
    summary = dict(version=1, source_sha=SOURCE, candidate_sha=args.head,
                   host=socket.gethostname(), host_uid=os.geteuid(), accel='kvm',
                   mem_mb=args.mem,
                   binary_sha256=sha(binary), limitation=LIMITATION,
                   crash_binary_sha256=sha(payload/'bin/crash'),
                   qualification='guest-reset-only', cycles_per_mode=args.cycles,
                   binary_build=command('go', 'version', '-m', str(binary)),
                   replay_scope='Unqualified synthetic-format projection of live receipts and recovered bytes; no native FUA claim.',
                   userland_sha256=sha(args.matrix_home/'build/userland.cpio'),
                   qemu_version=command(args.qemu, '--version'),
                   inputs={}, cases=[])
    for kid in args.kernel:
        kernel = args.matrix_home/'cache/kernels'/kid
        summary['inputs'][kid] = {name: sha(kernel/name) for name in
                                 ['vmlinuz', 'modules.cpio', 'kinfo.json', 'fetch.json']}
        shutil.copy2(kernel/'kinfo.json', args.out/(kid+'-kinfo.json'))
        shutil.copy2(kernel/'fetch.json', args.out/(kid+'-fetch.json'))
        for mode in ['sync', 'buffered']:
            for cycle in range(1, args.cycles+1):
                case = f'{kid}/{mode}/{cycle:02d}'
                folder = args.work/case
                folder.mkdir(parents=True)
                disk = folder/'disk.ext4'
                with disk.open('wb') as f:
                    f.truncate(64*1024*1024)
                record = dict(kernel=kid, mode=mode, cycle=cycle, case=case)
                try:
                    messages, stopped = boot(args, kernel, args.work, case, 'write', disk)
                    meta, armed = messages[0], messages[-1]
                    assert meta['uname'] == json.loads((kernel/'kinfo.json').read_text())['kver']
                    events = [m['event'] for m in messages if 'event' in m]
                    events.append(dict(seq=len(events)+1, epoch=0, kind='crash', model='synthetic'))
                    packet = dict(version=1, synthetic=True, qualification='unqualified',
                                  claims=dict(daemon_crash=False, guest_reset=False,
                                              physical_host_cache_loss=False),
                                  source_sha=SOURCE, candidate_sha=args.head,
                                  binary_sha256=sha(binary), size=8192, events=events, complete=True)
                    # No host filesystem operation modifies the disk between
                    # SIGKILL and reboot. Hash the regular image before launch.
                    reboot_disk_sha = sha(disk)
                    assert stopped['disk_sha256_after_kill'] == reboot_disk_sha
                    recovered, reboot = boot(args, kernel, args.work, case, 'recover', disk,
                                             packet, armed['flushed_generations'])
                    result = recovered[-1]
                    record.update(status='PASS' if successful(result) else 'FAIL',
                                  meta=meta, armed=armed, stop=stopped, reboot=reboot)
                    record['reboot']['disk_sha256_before_boot'] = reboot_disk_sha
                    if record['status'] != 'PASS':
                        record['bug'] = f'durability-{kid}-{mode}-cycle-{cycle}'
                except Exception as exc:
                    record.update(status='ERROR', error=repr(exc),
                                  bug=f'durability-{kid}-{mode}-cycle-{cycle}')
                target = args.out/case
                target.mkdir(parents=True)
                for phase in ['write', 'recover']:
                    for name in ['receipts.jsonl', 'console.log', 'qemu.log', 'command.json']:
                        src = folder/phase/name
                        if src.exists():
                            with src.open('rb') as f, gzip.open(target/(phase+'-'+name+'.gz'), 'wb') as g:
                                shutil.copyfileobj(f, g)
                summary['cases'].append(record)
                (args.out/'durability.json').write_text(json.dumps(summary, indent=2)+'\n')
                print(case, record['status'], record.get('error', ''), flush=True)
    with (args.out/'SHA256SUMS').open('w') as sums:
        for path in sorted(args.out.rglob('*')):
            if path.is_file() and path.name != 'SHA256SUMS':
                sums.write(f'{sha(path)}  {path.relative_to(args.out)}\n')
    return int(any(c['status'] != 'PASS' for c in summary['cases']))


if __name__ == '__main__':
    raise SystemExit(main())
