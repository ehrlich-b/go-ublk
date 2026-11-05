#!/usr/bin/env python3
"""Disposable guest only: write receipts, then inspect the rebooted ext4 disk."""
import base64
import copy
import hashlib
import json
import mmap
import os
from pathlib import Path
import subprocess
import time

ROOT = Path('/mnt/data')
BIN = Path('/payload/bin')
REPLAY = '/payload/durability/witness_replay.py'


def sha(data):
    return hashlib.sha256(data).hexdigest()


def run(*args):
    return subprocess.check_output(args, stderr=subprocess.STDOUT, text=True)


def emit(value, acknowledge=True):
    serial.write((json.dumps(value, sort_keys=True) + '\n').encode())
    if acknowledge and serial.readline() != b'OK\n':
        raise RuntimeError('external receipt handshake failed')


def oracle(packet, root):
    witness = Path('/tmp/replay-witness.json')
    witness.write_text(json.dumps(packet))
    p = subprocess.run(['python3', REPLAY, '--witness', str(witness),
                        '--guest-root', str(root), '--binary', str(BIN / 'ublk-loop'),
                        '--source-sha', args['source'], '--candidate-sha', args['candidate']],
                       capture_output=True, text=True)
    return dict(rc=p.returncode, result=json.loads(p.stdout))


def observations(data):
    return [dict(offset=i, length=512, data_sha256=sha(data[i:i+512]))
            for i in range(0, len(data), 512)]


def start_loop(name):
    log = open('/tmp/' + name + '.log', 'w+')
    flags = ['-sync'] if args['mode'] == 'sync' else []
    p = subprocess.Popen([str(BIN / 'ublk-loop'), '-file', str(ROOT / name),
                          '-queues', '1', '-depth', '16', *flags], stdout=log, stderr=log)
    for _ in range(200):
        log.seek(0)
        for line in log:
            if line.startswith('Device created: '):
                dev = line.split()[-1]
                cache = Path('/sys/block', Path(dev).name, 'queue/write_cache').read_text().strip()
                expected = 'write through' if args['mode'] == 'sync' else 'write back'
                assert cache == expected, (cache, expected)
                log.close()
                return p, dev, cache
        if p.poll() is not None:
            raise RuntimeError('ublk-loop failed: ' + Path(log.name).read_text())
        time.sleep(.05)
    raise RuntimeError('ublk-loop startup timed out')


def write():
    run('mkfs.ext4', '-q', '-F', '/dev/vda')
    run('mount', '-t', 'ext4', '/dev/vda', str(ROOT))
    for name, size in [('replay.img', 8192), ('stress.img', 32768)]:
        with (ROOT / name).open('wb') as f:
            f.truncate(size)
            f.flush()
            os.fsync(f.fileno())
    os.sync()  # Persist file creation before any tested write.
    stress, stress_dev, cache = start_loop('stress.img')
    bounded, device, _ = start_loop('replay.img')
    with open('/tmp/crash.log', 'w') as log:
        writer = subprocess.Popen([str(BIN / 'crash'), 'write', '-device', stress_dev,
                                   '-witness', '/tmp/generation', '-workers', '2'],
                                  stdout=log, stderr=subprocess.STDOUT)
    emit(dict(kind='meta', uname=os.uname().release, mode=args['mode'],
              cycle=int(args['cycle']), source_sha=args['source'], candidate_sha=args['candidate'],
              binary_sha256=sha((BIN / 'ublk-loop').read_bytes()), size=8192,
              write_cache=cache, backing_filesystem='ext4', disk='/dev/vda'))
    seq = 0

    def event(kind, **fields):
        nonlocal seq
        seq += 1
        emit(dict(event=dict(seq=seq, epoch=0, kind=kind, **fields)))

    # Unique blocks retain every witnessed generation, rather than allowing a
    # newer write to mask a lost older value. O_DIRECT bypasses block page cache.
    fd = os.open(device, os.O_RDWR | os.O_DIRECT)
    buf = mmap.mmap(-1, 4096)
    for generation in range(16):
        ident = f'g{generation}'
        seed = f"{args['candidate']}:{args['mode']}:{args['cycle']}:{generation}".encode()
        data = hashlib.shake_256(seed).digest(512)
        op = 'FUA' if args['mode'] == 'sync' else 'WRITE'
        # FUA is the replay's abstract persistence boundary, not a claim of
        # native FUA advertising. The actual CLI uses O_DSYNC write-through.
        event('submit', id=ident, op=op, offset=generation*512, length=512,
              data_hex=data.hex(), data_sha256=sha(data))
        buf[:512] = data
        assert os.pwrite(fd, memoryview(buf)[:512], generation*512) == 512
        event('ack', id=ident)
        if args['mode'] == 'buffered':
            event('submit', id=ident+'f', op='FLUSH', offset=0, length=0,
                  data_hex='', data_sha256=sha(b''))
            os.fsync(fd)  # A real block-device flush to the buffered backend.
            event('ack', id=ident+'f')
    deadline = time.monotonic() + 30
    while True:
        if writer.poll() is not None:
            raise RuntimeError(Path('/tmp/crash.log').read_text())
        generations = int(Path('/tmp/generation').read_text())
        if generations >= 2:
            break
        assert time.monotonic() < deadline, 'vacuous crash witness'
        time.sleep(.05)
    assert stress.poll() is None and bounded.poll() is None
    # Host fsyncs this receipt and SIGKILLs QEMU without acknowledging it.
    # The crash writer remains live and no sync/teardown follows this point.
    emit(dict(kind='armed', flushed_generations=generations, writers_active=True,
              crash_output=Path('/tmp/crash.log').read_text()))
    raise RuntimeError('host acknowledged armed instead of killing QEMU')


def recover():
    run('mount', '-t', 'ext4', '/dev/vda', str(ROOT))
    packet = json.loads(Path('/external/witness.json').read_text())
    data = (ROOT / 'replay.img').read_bytes()
    packet['events'].append(dict(seq=len(packet['events'])+1, epoch=0, kind='recover',
                                 image='replay.img', observations=observations(data)))
    positive = oracle(packet, ROOT)
    check = subprocess.run([str(BIN / 'crash'), 'check', '-target', str(ROOT/'stress.img'),
                            '-witness', '/external/generation', '-min-flushed', '2'],
                           capture_output=True, text=True)
    controls = {}
    control_root = Path('/tmp/controls')
    control_root.mkdir()
    stress_data = (ROOT / 'stress.img').read_bytes()
    for name in ['lost', 'torn']:
        damaged = bytearray(data)
        if name == 'lost':
            damaged[:512] = bytes(512)
        else:
            damaged[256:512] = bytes(256)
        (control_root / 'replay.img').write_bytes(damaged)
        negative = copy.deepcopy(packet)
        negative['events'][-1]['observations'] = observations(damaged)
        replay_control = oracle(negative, control_root)
        damaged_stress = bytearray(stress_data)
        if name == 'lost':
            damaged_stress[:4096] = bytes(4096)
        else:
            damaged_stress[32] ^= 1
        (control_root / 'stress.img').write_bytes(damaged_stress)
        p = subprocess.run([str(BIN/'crash'), 'check', '-target', str(control_root/'stress.img'),
                            '-witness', '/external/generation', '-min-flushed', '2'],
                           capture_output=True, text=True)
        controls[name] = dict(replay=replay_control, crash_rc=p.returncode,
                              crash_output=p.stdout+p.stderr)
    emit(dict(kind='recovered', uname=os.uname().release, replay=positive,
              crash_rc=check.returncode, crash_output=check.stdout+check.stderr,
              controls=controls, packet=packet, image_base64=base64.b64encode(data).decode(),
              stress_base64=base64.b64encode(stress_data).decode()), acknowledge=True)


if __name__ == '__main__':
    assert os.geteuid() == 0 and os.uname().nodename == 'matrix-durability'
    args = dict(word.removeprefix('goublk.').split('=', 1)
                for word in Path('/proc/cmdline').read_text().split()
                if word.startswith('goublk.') and '=' in word)
    assert args['durability'] == '1'
    serial = open('/dev/ttyS1', 'r+b', buffering=0)
    try:
        if args['phase'] == 'write':
            write()
        else:
            assert args['phase'] == 'recover'
            recover()
    except Exception as exc:
        emit(dict(kind='error', error=repr(exc)), acknowledge=False)
        raise
