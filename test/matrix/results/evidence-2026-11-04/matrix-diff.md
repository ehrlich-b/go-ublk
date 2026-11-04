# Matrix comparison against 2026-10-04

Counts are pass/fail/skip/error; payload groups differ from the historical run, so counts are not directly comparable.

| Current run | 10/04 row |
|---|---|
| mainline-6.12.115: pass 48/0/17/0; oops: none | mainline-6.12.112: pass 58/0/17/0; oops: none |
| mainline-6.18.60: pass 53/0/13/0; oops: none | mainline-6.18.55: pass 63/0/13/0; oops: none |
| mainline-7.0.14: pass 63/0/3/0; oops: none | mainline-7.0.14: pass 73/0/3/0; oops: none |
| mainline-7.1.13: pass 64/0/2/0; oops: none | mainline-7.1.13: pass 74/0/2/0; oops: none |
| mainline-7.2.15: pass 64/0/2/0; oops: none | mainline-7.2.6: pass 74/0/2/0; oops: none |
| mainline-7.3.1: pass 65/0/0/0; oops: none | mainline-7.3-rc3: pass 75/0/0/0; oops: none |
| ubuntu-24.04-hwe-6.17.0-40: timeout 1/1/0/8; oops: [    5.247796] BUG: kernel NULL pointer dereference, address: 0000000000000000<br>[    5.252533] Oops: Oops: 0000 [#1] SMP NOPTI | ubuntu-24.04-hwe-6.17.0-40: fail 10/1/0/2; oops: [   18.002829] BUG: kernel NULL pointer dereference, address: 0000000000000000<br>[   18.006348] Oops: Oops: 0000 [#1] SMP NOPTI<br>[  445.834919] BUG: kernel NULL pointer dereference, address: 0000000000000000<br>[  445.834919] Oops: Oops: 0000 [#2] SMP NOPTI<br>[  762.689886] BUG: kernel NULL pointer dereference, address: 0000000000000000<br>[  762.692892] Oops: Oops: 0000 [#3] SMP NOPTI |
| ubuntu-24.04-hwe-7.0.0-38: pass 63/0/2/0; oops: none | ubuntu-24.04-hwe-7.0.0-38: pass 73/0/2/0; oops: none |

## Current failed, error, or timed-out tests

- ubuntu-24.04-hwe-6.17.0-40: io/integrity/q1-d1-bs512 (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/integrity/q1-d64-bs512 (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/integrity/q2-d32-bs4096 (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/integrity/q4-d128-bs512 (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/integrity/q4-d16-bs4096-maxio64k (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/integrity-buffered (timeout): no result after 3m0s
- ubuntu-24.04-hwe-6.17.0-40: io/boundaries (timeout): no result after 1m0s
- ubuntu-24.04-hwe-6.17.0-40: io/flush (timeout): guest killed after 1200s wall clock
- ubuntu-24.04-hwe-6.17.0-40: kernel-log (fail): 2 oops/hang line(s); first: [    5.247796] BUG: kernel NULL pointer dereference, address: 0000000000000000
[
 5.248564] #PF: supervisor read access in kernel mode
[    5.252533] #PF: error_code(0x0000) - not-present page
[    5.252533] PGD b393067 P4D b393067 PUD 3094067 PMD 0
[    5.252533] Oops: Oops: 0000 [#1] SMP NOPTI
[    5.252533] CPU: 0 UID: 0 PID: 183 Comm: iou-wrk-176 Not tainted 6.17.0-40-generic #40~24.04.1-Ubuntu PREEMPT(voluntary)
[    5.252533] Hardware name: QEMU Standard PC (i440FX + PIIX, 1996), BIOS 1.16.3-debian-1.16.3-2 04/01/2014
[    5.252533] RIP: 0010:ublk_init_queues+0x4e/0x1f0 [ublk_drv]
[    5.252533] Code: 48 c7 c0 40 bc 3c 84 31 db 48 89 45 d0 45 0f b7 6f 0a 8b 35 c4 cb 87 c3 31 c0 45 8d 65 01 41 c1 e4 06 eb 12 49 8b 4f 50 89 c2 <3b> 1c 91 0f 84 25 01 00 00 83 c0 01 89 c2 48 c7 c7 60 b5 23 83 e8
[    5.252533] RSP: 0018:ffffd319002bbbd0 EFLAGS: 00010293
[    5.252533] RAX: 0000000000000000 RBX: 0000000000000000 RCX: 0000000000000000
[    5.252533] RDX: 0000000000000000 RSI: 0000000000000002 RDI: 0000000000000000
[    5.252533] RBP: ffffd319002bbc08 R08: 0000000000000000 R09: 0000000000000000
[    5.252533] R10: 0000000000000000 R11: 0000000000000000 R12: 0000000000000080
[

## Earlier attempts and fixes

- The initial 7.3.1 loop check failed after a single D-state snapshot included `awk`. The loop harness now requires the same PID and command in consecutive samples; `scripts/test-vm-loop-dstate.sh` covers transient, persistent, and changed-command cases. The full 7.3.1 rerun passed.
- The 2048 MiB HWE 7.0.0-38 and fixed 7.3.1 runs failed `loop-e2e` when the guest OOM killer killed `verify`; the full reruns at 4096 MiB passed. These were guest memory-limit failures, not completed data-integrity comparisons.
- The first four launches failed before guest boot because the unpacked QEMU wrapper did not specify the BIOS path. The wrapper was corrected and each guest rerun.
- The control was allowed to reach the 1200-second harness timeout after the known `ublk_init_queues` NULL-pointer oops; the timeout is expected and is not a passing kernel run.

All raw guest console, result and QEMU logs from every attempt are compressed under `evidence/guest-logs/`.

The final selected runs have no new failures outside the known-bad control. Earlier transient D-state and guest-memory failures, and their reruns, are described above.
