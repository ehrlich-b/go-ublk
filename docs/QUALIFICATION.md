# Debian guest qualification

| Input | Value |
| --- | --- |
| Runtime commit | `4df45301e8c7ffa0ceb58006407162aeedeb294e` |
| Kernel | `6.12.115+deb13.1-cloud-amd64` |
| Receipt SHA-256 | `0995837f8828a19b0eb74e149743cbfb36a0ddd0b342292a25a624ca0b09bfb2` |

This receipt covers the static `examples/ublk-mem` binary at the runtime
commit above in a disposable networkless KVM guest. All guest device
operations ran inside that guest.

All other kernels are unqualified.

| Check | Result | Observation |
| --- | --- | --- |
| `verify-q1` | PASS | One queue, 256 MiB written and read with fio CRC32C. |
| `verify-q2` | PASS | Two queues, 256 MiB written and read with fio CRC32C. |
| `sigterm-under-io` | PASS | Completed writes advanced while fio was live. SIGTERM exited cleanly and both device nodes cleared. |
| `sigkill-01` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-02` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-03` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-04` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-05` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-06` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-07` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-08` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-09` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `sigkill-10` | PASS | Killed only the server. `ublk-mem --del=all` cleared both device nodes. |
| `verify-fresh` | PASS | A fresh server wrote and read 32 MiB with fio CRC32C. |

The receipt directory includes `results.json`, the raw receipt stream
(`serial.log`), kernel and QEMU diagnostics (`console.log`), fio JSON and
stderr, per-server logs, and build and boot inputs. With that directory at
`../evidence/guest` relative to the checkout, verify the receipt offline.

```sh
python3 -B scripts/guest/check-receipt.py ../evidence/guest/results.json docs/QUALIFICATION.md
```

See the [guest harness](../scripts/guest/README.md) for the reproduction steps.
