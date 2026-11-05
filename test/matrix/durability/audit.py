#!/usr/bin/env python3
"""Device-free recheck of retained guest receipts, images and negative controls."""
import argparse
import base64
import gzip
import hashlib
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile

from run import LIMITATION, REPO, SOURCE, sha, successful


def require(value, detail):
    if not value:
        raise ValueError(detail)


def git(*args):
    return subprocess.check_output(['git', *args], cwd=REPO, text=True).strip()


def load_gzip(path):
    with gzip.open(path, 'rt') as stream:
        return stream.read()


def expected_events(head, mode, cycle):
    events = []

    def event(kind, **fields):
        events.append(dict(seq=len(events)+1, epoch=0, kind=kind, **fields))

    for generation in range(16):
        ident = f'g{generation}'
        seed = f'{head}:{mode}:{cycle}:{generation}'.encode()
        data = hashlib.shake_256(seed).digest(512)
        event('submit', id=ident, op='FUA' if mode == 'sync' else 'WRITE',
              offset=generation*512, length=512, data_hex=data.hex(),
              data_sha256=hashlib.sha256(data).hexdigest())
        event('ack', id=ident)
        if mode == 'buffered':
            event('submit', id=ident+'f', op='FLUSH', offset=0, length=0,
                  data_hex='', data_sha256=hashlib.sha256(b'').hexdigest())
            event('ack', id=ident+'f')
    return events


def policy(summary):
    require(os.geteuid() != 0 and socket.gethostname() != 'forge', 'unsuitable host')
    require(summary['host_uid'] != 0 and summary['host'] != 'forge', 'host root or forge')
    require(summary['source_sha'] == SOURCE and summary['candidate_sha'] == git('rev-parse', 'HEAD'),
            'stale source or candidate')
    subprocess.run(['git', 'merge-base', '--is-ancestor', SOURCE, 'HEAD'], cwd=REPO, check=True)
    identities = git('log', '--format=%an <%ae>|%cn <%ce>|%s', SOURCE+'..HEAD').splitlines()
    require(identities, 'no candidate commit')
    for line in identities:
        author, committer, subject = line.split('|', 2)
        require(author == committer == 'Bryan Ehrlich <ehrlich.bryan@gmail.com>', 'commit identity')
        require(bool(subject) and '\n' not in subject, 'commit subject')
    require(summary['qualification'] == 'guest-reset-only' and summary['limitation'] == LIMITATION,
            'qualification boundary')
    require('synthetic-format projection' in summary['replay_scope'], 'projection must be explicit')
    require('vcs.revision='+summary['candidate_sha'] in summary['binary_build'] and
            'vcs.modified=false' in summary['binary_build'], 'binary source identity')


def audit(args):
    root = args.evidence.resolve()
    summary = json.loads((root/'durability.json').read_text())
    policy(summary)
    sums = (root/'SHA256SUMS').read_text().splitlines()
    listed = set()
    for line in sums:
        digest, name = line.split('  ', 1)
        path = root/name
        require(not path.is_symlink() and path.resolve().is_relative_to(root), 'checksum path')
        require(sha(path) == digest, 'checksum mismatch: '+name)
        require(name not in listed, 'duplicate checksum path')
        listed.add(name)
    require(listed == {str(p.relative_to(root)) for p in root.rglob('*')
                       if p.is_file() and p.name != 'SHA256SUMS'}, 'incomplete checksums')
    cases = summary['cases']
    require(summary['cycles_per_mode'] == args.cycles, 'wrong cycle count')
    require(len(summary['inputs']) == 2 and 'mainline-6.12.115' in summary['inputs'] and
            args.newest in summary['inputs'], 'wrong kernel matrix')
    wanted = {(kid, mode, n) for kid in summary['inputs'] for mode in ['sync', 'buffered']
              for n in range(1, args.cycles+1)}
    require(len(cases) == len(wanted) and
            {(c['kernel'], c['mode'], c['cycle']) for c in cases} == wanted, 'incomplete matrix')
    args.scratch.mkdir(parents=True, exist_ok=True)
    scratch = Path(tempfile.mkdtemp(prefix='recheck-', dir=args.scratch))
    binaries = {}
    for name, identity in [('ublk-loop', 'binary_sha256'), ('crash', 'crash_binary_sha256')]:
        binary = scratch/name
        binary.write_bytes(gzip.decompress((root/(name+'.gz')).read_bytes()))
        require(sha(binary) == summary[identity], name+' binary hash')
        binary.chmod(0o700)
        binaries[name] = binary
    for case in cases:
        kid, mode, cycle = case['kernel'], case['mode'], case['cycle']
        label = f'{kid}/{mode}/{cycle:02d}'
        folder = root/label
        require(case['case'] == label and case['status'] == 'PASS', label+' failed')
        kinfo = json.loads((root/(kid+'-kinfo.json')).read_text())
        require(sha(root/(kid+'-kinfo.json')) == summary['inputs'][kid]['kinfo.json'], 'kinfo hash')
        require(sha(root/(kid+'-fetch.json')) == summary['inputs'][kid]['fetch.json'], 'fetch hash')
        streams = {}
        for phase in ['write', 'recover']:
            streams[phase] = [json.loads(line) for line in
                              load_gzip(folder/(phase+'-receipts.jsonl.gz')).splitlines()]
            cmd = json.loads(load_gzip(folder/(phase+'-command.json.gz')))
            require(cmd[cmd.index('-accel')+1] == 'kvm', 'wrong accelerator')
            require(int(cmd[cmd.index('-m')+1]) == summary['mem_mb'] >= 2048,
                    'insufficient or inconsistent guest memory')
            disk = cmd[cmd.index('-drive')+1]
            require(disk.endswith(',format=raw,if=virtio,cache=none'), 'wrong disk transport')
            require('goublk.phase='+phase in cmd[cmd.index('-append')+1], 'wrong guest phase')
            if phase == 'write':
                disk_path = disk
            else:
                require(disk == disk_path, 'reboot changed disks')
            console = load_gzip(folder/(phase+'-console.log.gz'))
            require(kinfo['kver'] in console, 'missing kernel console')
            require(not any(word in console for word in ['BUG:', 'Oops:', 'Kernel panic',
                                                         'general protection fault']), 'kernel failure')
        meta, armed = streams['write'][0], streams['write'][-1]
        require(meta == case['meta'] and armed == case['armed'], 'receipt/summary mismatch')
        require(meta['uname'] == kinfo['kver'] and meta['mode'] == mode and meta['cycle'] == cycle,
                'kernel or mode identity')
        require(meta['source_sha'] == SOURCE and meta['candidate_sha'] == summary['candidate_sha'] and
                meta['binary_sha256'] == summary['binary_sha256'], 'guest binary identity')
        require(meta['write_cache'] == ('write through' if mode == 'sync' else 'write back') and
                meta['backing_filesystem'] == 'ext4' and meta['disk'] == '/dev/vda', 'guest storage')
        events = expected_events(summary['candidate_sha'], mode, cycle)
        require(streams['write'][1:-1] == [dict(event=e) for e in events], 'incomplete external receipts')
        require(armed['kind'] == 'armed' and armed['flushed_generations'] >= 2 and
                armed['writers_active'] is True and 'direct=true' in armed['crash_output'] and
                'stopped cleanly' not in armed['crash_output'], 'vacuous crash writer')
        require(case['stop']['signal'] == 'SIGKILL' and case['stop']['returncode'] == -9 and
                case['stop']['durable_receipt_ns'] <= case['stop']['killed_ns'], 'reset ordering')
        require(case['reboot']['returncode'] == 0 and case['stop']['disk_sha256_after_kill'] ==
                case['reboot']['disk_sha256_before_boot'], 'disk changed between boots')
        require(len(streams['recover']) == 1, 'unexpected recovery receipt')
        result = streams['recover'][0]
        require(result['kind'] == 'recovered' and result['uname'] == kinfo['kver'] and successful(result),
                'guest oracle/control failure')
        packet = result['packet']
        events.append(dict(seq=len(events)+1, epoch=0, kind='crash', model='synthetic'))
        require(packet['events'][:-1] == events, 'replay differs from external receipt history')
        image = base64.b64decode(result['image_base64'], validate=True)
        stress = base64.b64decode(result['stress_base64'], validate=True)
        require(len(image) == 8192 and len(stress) == 32768, 'wrong recovered image sizes')
        fixture = scratch/label
        guest = fixture/'guest'
        guest.mkdir(parents=True)
        witness = fixture/'witness.json'
        witness.write_text(json.dumps(packet))
        generation = fixture/'generation'
        generation.write_text(str(armed['flushed_generations'])+'\n')
        for control in ['positive', 'lost', 'torn']:
            bounded, torrent = bytearray(image), bytearray(stress)
            if control == 'lost':
                bounded[:512] = bytes(512)
                torrent[:4096] = bytes(4096)
            elif control == 'torn':
                bounded[256:512] = bytes(256)
                torrent[32] ^= 1
            (guest/'replay.img').write_bytes(bounded)
            (guest/'stress.img').write_bytes(torrent)
            # Recompute observations even for corrupt images: the oracle must
            # detect violated history, rather than a stale observation digest.
            packet['events'][-1]['observations'] = [
                dict(offset=i, length=512, data_sha256=hashlib.sha256(bounded[i:i+512]).hexdigest())
                for i in range(0, len(bounded), 512)]
            witness.write_text(json.dumps(packet))
            replay = subprocess.run(['python3', str(REPO/'test/durability/witness_replay.py'),
                                     '--witness', str(witness), '--guest-root', str(guest),
                                     '--binary', str(binaries['ublk-loop']), '--source-sha', SOURCE,
                                     '--candidate-sha', summary['candidate_sha']], capture_output=True, text=True)
            check = subprocess.run([str(binaries['crash']), 'check', '-target', str(guest/'stress.img'),
                                    '-witness', str(generation), '-min-flushed', '2'], capture_output=True, text=True)
            if control == 'positive':
                require(replay.returncode == check.returncode == 0, label+' positive oracle rejected')
            else:
                require(replay.returncode == check.returncode == 1 and
                        json.loads(replay.stdout)['reason'] == 'RECOVERY_DATA_MISMATCH' and
                        control.upper()+':' in check.stdout, label+' accepted '+control+' control')
        print(label+' PASS (replay + crash; lost/torn rejected)', flush=True)
    print(f'PASS: {len(cases)} guest resets; {LIMITATION}')


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--evidence', type=Path, required=True)
    ap.add_argument('--scratch', type=Path, required=True)
    ap.add_argument('--cycles', type=int, default=10)
    ap.add_argument('--newest', default='mainline-7.4-rc1')
    args = ap.parse_args()
    require(not args.scratch.resolve().is_relative_to(REPO), 'scratch must be outside checkout')
    audit(args)


if __name__ == '__main__':
    main()
