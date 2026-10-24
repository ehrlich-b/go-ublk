# Disposable kernels evidence adapter

`acceptance.py` checks a kernels packet for the existing
`ublk-retro-go-acceptance` owner. It consumes the existing matrix's
`console.log`, `results.log` and `run.json`; it does not replace the payload,
conformance suite, correctness oracles, or broader release matrix.

This is a read-only evidence adapter, not a VM executor. It cannot enforce
cgroups, authenticate an owner's identity, establish a chain of custody for
logs, or prove that a VMM executed the recorded arguments. A trusted owner must
collect those observations on an authorized disposable runner. An accepted
packet means the supplied evidence satisfies this contract. It never grants
release authority. A fabricated packet can satisfy a file format; the synthetic
unit tests demonstrate the format only.

## Start with two cells

1. The owner freezes all six input cells, including Linux 6.12 first and one
   regression cell second, selected for a documented reason from that manifest.
   Freeze a single source archive and one set of static binaries and images.
   Use exact kernel releases and SHA-256 references, never mutable image tags,
   latest-version selectors, or hashes copied from an older run.
2. Capture `ublk-suite -list` from that binary, without running any tests, and
   the complete package test-binary list from `build-payload.sh`. Preserve them
   verbatim as `suite_list` and `unit_list` (unit names are the `.test` basenames,
   e.g. `root`, `internal_ctrl`). The owner must compare these to the original
   unfiltered source inventory before approving the manifest. This adapter does
   not execute a supplied binary to rediscover its inventory.
3. Obtain explicit owner acceptance bound to the manifest hash **before any
   boot**. Reserve each guest's 4096 MiB and a separate positive VMM overhead
   allocation. Set aggregate cgroup v2 memory, CPU and process limits, place
   both VMMs in that cgroup, and record the readbacks. `JOBS=2` alone is not a
   resource cap. Determine sufficient overhead on the authorized runner; an
   example allocation is not proof of available memory.
4. Boot only the baseline/regression pair, each with two vCPUs, under KVM.
   Preserve `query-kvm` showing both `present` and `enabled`, guest boot serial,
   all checker output, resource observations, timeout and teardown records.
   Existence or permissions of `/dev/kvm` prove neither usable KVM nor boot.
   ublk access belongs only inside the guests. No host block device, host
   filesystem mount, network, drive, or device passthrough is permitted.
5. Check the initial packet with `--stage initial`. Resolve every failure before
   admitting more guests. Reuse the exact source and binary hashes for the
   remaining four cells, two at a time, only after the previous pair's VMMs exit
   and its aggregate cgroup is empty. Check the final packet without a stage
   override. An initial packet always reports four cells outstanding.
6. Reproduce a missing results-channel harness failure on a disposable runner.
   Keep the failed attempt and teardown separately; never use it as a passing
   kernel cell. Obtain the existing owner's receipt for the final packet.

The unmodified default inventory is `probe unit largeio verify loop suite`,
full profile, scale 1, empty suite run/skip selectors. `wzcheck` remains opt-in
and is not silently added to the default inventory. Missing output is blocked;
an original `skip` with a reason is retained in `unsupported`, never converted
to a pass. Failed data, ownership or cleanup checks, timeouts, and unexplained
kernel warnings block acceptance. Warnings may be explained only by exact
lines and reasons frozen in the approved manifest. Kernel oopses and OOMs fail
even if the original report's known-bug classifier suppresses them.

## Commands

Run commands from the checkout root. Keep the packet and every artifact outside
the checkout in a single evidence directory. The examples do not execute VMs:

```sh
nice -n 10 python3 -B test/matrix/acceptance.py prepare /path/to/evidence/packet.json
nice -n 10 python3 -B test/matrix/acceptance.py check /path/to/evidence/packet.json --stage initial
nice -n 10 python3 -B test/matrix/acceptance.py check /path/to/evidence/packet.json
nice -n 10 python3 -B test/matrix/acceptance.py check /path/to/evidence/packet.json --item A3
nice -n 10 python3 -B -m unittest discover -s test/matrix -p acceptance_test.py -v
```

`prepare` creates a pending packet for the current commit, with no manifest,
approval, runs, failure reproduction, or owner receipt. It refuses to overwrite
an existing file. `check` prints machine-readable results and exits 2 for
missing, malformed or failing evidence, or 0 for evidence completeness at the
explicit stage. Do not use offline unit-test success as live kernel evidence.

## Producer contract (version 1)

Every artifact reference has exactly `{"path":"relative/file","sha256":"64 lowercase hex digits"}`.
Paths must stay under the packet directory. Symlinks and special files are
rejected before opening, including `/dev/ublk-control` and FIFOs. Hashes cover
the original bytes, including empty output files. No file is rewritten or
deleted by `check`. Absolute paths in recorded QEMU argv are observations of the
original evidence directory; preserve that directory path when auditing them.

The packet contains:

| Field | Required value |
|---|---|
| `version`, `owner`, `adapter` | `1`, `ublk-retro-go-acceptance`, `kernels` |
| `candidate_commit` | Exact 40-hex source commit |
| `release_claim`, `dispatch_defaults_changed`, `lib_ublk_required` | All `false` |
| `broader_matrix_required` | `true` |
| `manifest`, `approval` | Artifact references described below |
| `runs` | Two initial or six complete run entries in manifest order |
| `pairs` | One initial or three complete pair entries |
| `failure_reproduction`, `handoff_receipt` | Artifact references described below |

The manifest JSON contains `source_commit`, `source_archive` (the immutable
source archive reference), `userland`, `payload`, `vmm` (QEMU executable),
`suite_list`, `unit_list`, and `binaries` (name to artifact reference).
`binaries` includes `ublk-suite`, `ublk-mem`, `ublk-loop`, `ublk-probe`, `verify`,
`integration/large-io`, and `unit/NAME` for every test binary in `unit_list`.
The trusted producer must bind these binaries to the archived source, retain
build provenance, and freeze archives before approval; matching artifact hashes
alone cannot establish how a binary was built.

`cells` is an array of exactly six objects with unique `id`, exact `release`,
`role` (`baseline`, `regression`, then four `remaining`), `selection_reason`
(mandatory for regression), and `kernel`, `modules`, `image` references. Each
image is the exact concatenation of common userland, common payload and that
cell's modules, matching the existing initramfs harness. `explained_warnings`
is an optional array of `{"line":"exact original line","reason":"owner explanation"}`.

Manifest `limits` contains positive integer `guests:2`, `vcpus:2`,
`memory_mib:4096`, `vmm_overhead_mib`, `memory_max_bytes`, `cpu_quota_us`,
`cpu_period_us`, `pids_max`, and `timeout_s`. Aggregate memory must be
`2 * (4096 + vmm_overhead_mib) * 1048576`. CPU quota and period are the
owner-approved aggregate cgroup limit, covering the VMMs and their threads.

The approval JSON contains `owner`, `accepted:true`, `manifest_sha256`, and
positive Unix seconds `accepted_at`. Validate the author's identity out of band;
writing this object yourself does not obtain owner acceptance.

Each run entry has `id` and references `runtime`, `argv`, `query_kvm`, `console`,
`results`, `dmesg`, `qemu_log`, `run_json`, `timeout`, and `cleanup`:

- `runtime` JSON: `accel:"kvm"`, `vcpus:2`, `memory_mib:4096`, `vmm_pid`,
  Unix seconds `started_at`/`ended_at`, `groups` (default inventory array above),
  `profile:"full"`, `scale:1`, `suite_run:""`, `suite_skip:""`, and
  `input_hashes`. That object contains digests for `source_archive`, `userland`,
  `payload`, `kernel`, `modules`, `image`, and a `binaries` name-to-digest map.
  Capture these from actual inputs used for each run, not just the manifest.
- `argv` JSON: the actual argv array including the frozen QEMU executable. The
  adapter permits only the fixed direct-kernel initramfs invocation shown in
  `acceptance.py` (`APPEND` and `a1`), with `-qmp stdio` for the independent
  `query-kvm` observation. This mirrors the existing KVM boot arguments and adds
  QMP; it does not change `run-one.sh` or any dispatch defaults. VMM launch,
  QMP collection and cgroup enforcement remain the authorized owner's work.
- `query_kvm` JSON: the original QMP response
  `{"return":{"enabled":true,"present":true}}` (a top-level QMP `id` is fine).
- `console`/`results`/`run_json`: unchanged matrix serial log, original JSONL
  checker output and original `report.py parse` output. A fallback console copy
  cannot replace a lost results channel for this acceptance.
- `dmesg`: the exact text between the existing guest's
  `@@GOUBLK-DMESG-BEGIN@@`/`@@GOUBLK-DMESG-END@@` serial markers, with its final
  newline. Preserve the full console as well.
- `timeout` JSON: `limit_s` matching the manifest, `timed_out:false`,
  `qemu_rc:0`, `stop_reason:"guest-poweroff"`. An abnormal stop fails.
- `cleanup` JSON: empty arrays `owned_devices_before`, `owned_devices_after`,
  `leaked_processes`, `mounts_after`, `ownership_changes`, and `vmm_exited:true`.
  The producer must observe these in the guest and runner rather than infer
  them from a successful checker exit.

Each pair has `cells` (two manifest IDs) and a `caps` JSON reference. Caps
contain references to raw `memory_max` (`memory.max`), `cpu_max` (`cpu.max`),
`pids_max` (`pids.max`), `procs_during` and `procs_after` (`cgroup.procs` during
execution and after teardown). The during snapshot must contain both recorded
VMM PIDs; the after snapshot must be empty. Also record Unix seconds
`applied_at`/`released_at` spanning both guest lifetimes, `memory_peak_bytes`,
and per-VMM `vmm_overhead_reserved_mib`. `isolation` is a reference to trusted
runner observations with exactly `guest_only_ublk:true`,
`host_block_devices:[]`, and `host_device_passthrough:false`. Keep the supporting
runner isolation and cgroup observation logs alongside the packet. The adapter
checks the observations; it does not establish their authenticity or enforce
the limits itself.

`failure_reproduction` JSON contains `injection:"missing-results-channel"`,
`observed:"harness-failure"`, a nonzero `exit_code`, and original `console`,
empty `results`, `checker_output` (including the missing-channel diagnosis),
and `teardown` references from the failed attempt. The offline tests inject
that failure into synthetic inputs and capture the actual adapter diagnosis;
a live harness reproduction remains a separate owner obligation.
The reproduction also records the baseline `cell`, its exact `input_hashes`,
and `qemu_log` and `timeout` references. Its timeout and teardown JSON use the
same normal-poweroff and empty-cleanup contracts as the successful cells; a
failed injected attempt's cleanup still blocks acceptance.

The receipt JSON contains `owner`, `received:true`, and `packet_sha256` of the
canonical packet object **excluding** `handoff_receipt` (sorted JSON keys,
compact separators, UTF-8, as `canonical()` implements). Obtain the receipt
from the existing owner; a prepared pending packet is not evidence of delivery.

No release claim, dispatch-default change, lib-ublk prerequisite, or authority
to bypass the original broader release matrix follows from this adapter.
