#!/usr/bin/env python3
"""Generate bounded, hash-pinned G4/G7 trials; never contact or alter a host."""
import argparse
import hashlib
import json
import re
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parent.parent
MANIFEST = ROOT / 'scripts/batch-copy-manifest.json'


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def git(*args):
    return subprocess.check_output(['git', '-C', str(ROOT), *args], text=True).strip()


def provenance(binary_dir):
    paths = git('ls-files').splitlines()
    # Include newly authored tooling while developing; clean-tree enforcement is guest-only.
    paths += [str(p.relative_to(ROOT)) for p in (ROOT / 'scripts').glob('batch-copy-*') if p.is_file()]
    sources = {p: digest(ROOT / p) for p in sorted(set(paths)) if (ROOT / p).is_file()}
    tree = hashlib.sha256(json.dumps(sources, sort_keys=True).encode()).hexdigest()
    binaries = {}
    for name in ('ublk-mem', 'ublk-loop', 'verify'):
        path = Path(binary_dir) / name
        binaries[name] = {'path': str(path), 'sha256': digest(path) if path.is_file() else None}
    return {'head': git('rev-parse', 'HEAD'), 'tree_sha256': tree, 'sources': sources,
            'dirty': bool(git('status', '--porcelain')), 'binaries': binaries}


def schedule(cohort, rounds):
    """Two A/A pilots and a baseline repeat in every interleaved A/B round."""
    entries = []
    def add(variant, phase, kind, round_number):
        entries.append({'id': f"{cohort['id']}-{len(entries):02d}", 'variant': variant,
                        'phase': phase, 'kind': kind, 'round': round_number,
                        'number_ios_per_job': cohort['geometry']['number_ios_per_job'] if phase == 'timed' else 4096})
    add('A', 'timed', 'pilot', 0)
    add('A', 'timed', 'pilot', 0)
    for round_number in range(1, rounds + 1):
        order = ['A', 'B'] if round_number % 2 else ['B', 'A']
        for variant in order:
            add(variant, 'timed', 'primary', round_number)
        add('A', 'timed', 'aa', round_number)
    for variant in ('A', 'B'):
        add(variant, 'profile', 'diagnostic', 0)
    return entries


def make_cohort(group, kernel, backend, queues, depth, block, rw, fio_depth, b_mode):
    identity = f'{group}-{kernel}-{backend}-q{queues}-d{depth}-b{block}-{rw}-f{fio_depth}-{b_mode}'
    geometry = {'queues': queues, 'depth': depth, 'size_bytes': 512 * 1024**2,
                'max_io_bytes': 1024**2, 'threads_per_queue': 1,
                'fio_jobs': queues, 'fio_depth': fio_depth, 'block_bytes': block,
                'rw': rw, 'read_percent': {'randread': 100, 'read': 100, 'write': 0, 'randrw': 70}[rw],
                'direct': True, 'ioengine': 'io_uring', 'number_ios_per_job': 1048576 if block == 4096 else 131072,
                'seed': 20261010}
    def variant(protocol, copy_mode, target=backend):
        required = (['BATCH_IO'] if protocol == 'batch' else [])
        required += {'default': [], 'user': ['USER_COPY'], 'zero': ['SUPPORT_ZERO_COPY']}[copy_mode]
        if protocol == 'batch' and copy_mode == 'zero':
            required += ['AUTO_BUF_REG']
        return {'backend': target, 'protocol': protocol, 'copy': copy_mode,
                'requires': required, 'support': 'requires_guest_probe',
                'semantics': 'retained volatile RAM', 'eligible_for_winner': target != 'brd'}
    a = variant('per-tag', 'default')
    b = variant('batch' if group == 'G4' else 'per-tag', 'default' if group == 'G4' or b_mode == 'brd' else b_mode,
                'brd' if b_mode == 'brd' else backend)
    if backend == 'mem' and b_mode == 'zero':
        b.update(support='unsupported', reason='RAM example has no ZeroCopyFile')
    if b_mode == 'brd':
        b.update(support='context', reason='brd fixed geometry cannot match requested ublk queues/depth')
    return {'id': identity, 'group': group, 'kernel_series': kernel,
            'geometry': geometry, 'variants': {'A': a, 'B': b}}


def generate(*, rounds=3, kernels=('7.0', '7.1', '7.2', '7.3'), binary_dir='.scratch/vm-bin',
             dispatch_head=None, include_g7=True):
    if rounds < 3 or rounds > 10:
        raise ValueError('rounds must be 3..10')
    if not kernels or len(set(kernels)) != len(kernels) or any(k not in ('7.0', '7.1', '7.2', '7.3') for k in kernels):
        raise ValueError('kernel series must be unique supported 7.0/7.1/7.2/7.3 rows')
    if dispatch_head:
        if not re.fullmatch('[0-9a-f]{40}', dispatch_head):
            raise ValueError('dispatch head must be an exact 40-character local commit')
        if git('rev-parse', '--verify', dispatch_head + '^{commit}') != dispatch_head:
            raise ValueError('dispatch head must be an exact 40-character local commit')
        subprocess.run(['git', '-C', str(ROOT), 'merge-base', '--is-ancestor', dispatch_head, 'HEAD'], check=True)
    cohorts = []
    for kernel in kernels:
        for backend in ('mem', 'loop'):
            for queues in (1, 2, 4):
                for depth in (1, 32, 64, 128):
                    for fio_depth in sorted({1, depth}):
                        cohorts.append(make_cohort('G4', kernel, backend, queues, depth, 4096,
                                                   'randread', fio_depth, 'batch'))
                    if include_g7:
                        for block in (128 * 1024, 256 * 1024):
                            for rw in ('read', 'write', 'randrw'):
                                for mode in ('user', 'zero', 'brd'):
                                    cohorts.append(make_cohort('G7', kernel, backend, queues, depth,
                                                               block, rw, min(depth, 8), mode))
    for cohort in cohorts:
        cohort['schedule'] = schedule(cohort, rounds)
    manifest = json.loads(MANIFEST.read_text())
    return {'schema': 1, 'manifest': manifest, 'provenance': provenance(binary_dir),
            'dependency': {'final_wave3_dispatch_head': dispatch_head or 'REQUIRED-UNRUN',
                           'six_kernel_acceptance': 'REQUIRED-UNRUN'},
            'rounds': rounds, 'cohorts': cohorts,
            'policy': {'duration': 'fixed completed-I/O budget; fio runtime is a safety ceiling, never time_based',
                       'trial_timeout_seconds': 120, 'cohort_max_seconds': 1800,
                       'precondition': 'full-device CRC32C write and readback before each trial; bounded 120s each',
                       'warmup': 'separate 3s direct read or workload warmup; excluded from accounting',
                       'latency': 'fio clat_ns pooled histogram p50/p99/p99.9; completion latency, not full round-trip',
                       'cpu': 'server /proc/PID/stat + fio worker CPU; optional residual kernel CPU from pre-staged exclusive cgroup cpu.stat; absent kernel accounting is inconclusive; no system-busy attribution',
                       'copy_bytes': manifest['copy_accounting'],
                       'noise': 'maximum pilot A/A gap and RMS interleaved A/A gaps; winner strictly beyond twice the floor',
                       'profile': 'separate fresh-device passes after timed schedule; 4096 completed I/Os per job; strace summary plus submission-argument trace, one collector only',
                       'brd': 'explicit pre-staged guest-owned RAM baseline; no module load, fallback or matched-geometry claim'}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', required=True)
    parser.add_argument('--rounds', type=int, default=3)
    parser.add_argument('--kernels', default='7.0,7.1,7.2,7.3')
    parser.add_argument('--binary-dir', default='.scratch/vm-bin')
    parser.add_argument('--dispatch-head')
    parser.add_argument('--g4-only', action='store_true')
    args = parser.parse_args()
    try:
        plan = generate(rounds=args.rounds, kernels=tuple(args.kernels.split(',')),
                        binary_dir=args.binary_dir, dispatch_head=args.dispatch_head, include_g7=not args.g4_only)
    except (ValueError, subprocess.CalledProcessError) as exc:
        parser.error(str(exc))
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(plan, indent=2, sort_keys=True) + '\n')
    print(f"{len(plan['cohorts'])} cohorts; {sum(len(c['schedule']) for c in plan['cohorts'])} trial rows; {out}")


if __name__ == '__main__':
    main()
