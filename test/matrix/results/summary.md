# go-ublk kernel matrix

Generated 2026-11-04T12:40:17+00:00 against go-ublk `a1db7e6f01e1`. 8 kernels: 7 pass, 1 timeout.

Rows by the commit they ran: `0c7b156fccdf` 5, `a1db7e6f01e1` 3.

| Kernel id | Distro | uname -r | Base | ublk_drv | Features | Status | P/F/S/E | Oops | Wall | Failing tests |
|---|---|---|---|---|---|---|---|---|---|---|
| mainline-6.12.115 | Ubuntu mainline build | 6.12.115-0612115-generic | 6.12 | yes | 0x1fe | **pass** | 48/0/17/0 |  | 496s |  |
| mainline-6.18.60 | Ubuntu mainline build | 6.18.60-061860-generic | 6.18 | yes | 0x7fff | **pass** | 53/0/13/0 |  | 494s |  |
| mainline-7.0.14 | Ubuntu mainline build | 7.0.14-070014-generic | 7.0 | yes | 0x7ffff | **pass** | 63/0/3/0 |  | 504s |  |
| mainline-7.1.13 | Ubuntu mainline build | 7.1.13-070113-generic | 7.1 | yes | 0xfffff | **pass** | 64/0/2/0 |  | 266s |  |
| mainline-7.2.15 | Ubuntu mainline build | 7.2.15-070215-generic | 7.2 | yes | 0xfffff | **pass** | 64/0/2/0 |  | 284s |  |
| mainline-7.3.1 | Ubuntu mainline build | 7.3.1-070301-generic | 7.3 | yes | 0x1fffff | **pass** | 65/0/0/0 |  | 257s |  |
| ubuntu-24.04-hwe-6.17.0-40 | Ubuntu 24.04 HWE 6.17.0-40 (known-bad control) | 6.17.0-40-generic | 6.17 | yes | 0x7fff | **timeout** | 1/1/0/8 | YES | 1200s | io/integrity/q1-d1-bs512, io/integrity/q1-d64-bs512, io/integrity/q2-d32-bs4096, io/integrity/q4-d128-bs512, io/integrity/q4-d16-bs4096-maxio64k, io/integrity-buffered ... |
| ubuntu-24.04-hwe-7.0.0-38 | Ubuntu 24.04 HWE 7.0.0-38 (Slide-tested) | 7.0.0-38-generic | 7.0 | yes | 0x7ffff | **pass** | 63/0/2/0 |  | 265s |  |

## Details for runs that did not pass

### ubuntu-24.04-hwe-6.17.0-40 (6.17.0-40-generic): timeout
- `io/integrity/q1-d1-bs512` timeout: no result after 3m0s
- `io/integrity/q1-d64-bs512` timeout: no result after 3m0s
- `io/integrity/q2-d32-bs4096` timeout: no result after 3m0s
- `io/integrity/q4-d128-bs512` timeout: no result after 3m0s
- `io/integrity/q4-d16-bs4096-maxio64k` timeout: no result after 3m0s
- `io/integrity-buffered` timeout: no result after 3m0s
- `io/boundaries` timeout: no result after 1m0s
- `io/flush` timeout: guest killed after 1200s wall clock
- `kernel-log` fail:
  ```
  2 oops/hang line(s); first: [    5.247796] BUG: kernel NULL pointer dereference, address: 0000000000000000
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
  ```

