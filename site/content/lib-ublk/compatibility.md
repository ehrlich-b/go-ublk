---
title: "Kernel compatibility verification"
weight: 30
---

Status **INCOMPLETE**, edition **2026-10-23**, source version **unresolved**.
No minimum or maximum kernel, architecture, privilege mode or feature set has
been established for lib-ublk.

The [kernel ublk documentation](https://docs.kernel.org/6.12/block/ublk.html)
explains the framework. A library must still select opcodes and support its own
parameter layouts and negotiation path. ublk entering Linux 6.0 does not prove
a particular userspace library works on 6.0. A successful compile using new
headers is not proof that runtime feature negotiation works.

Inspect the source for legacy versus encoded command selection, missing
GET_FEATURES handling, accepted-flags checks, parameter-length/type validation,
unprivileged-device paths and page-size assumptions. Record each optional buffer,
batch, zoning and recovery mode separately. Do not transplant go-ublk's minimum
kernel or its matrix into this project's support statement.

In the disposable guest receipt, record full kernel build/configuration,
architecture, module and io_uring policy, requested and accepted parameters,
actual I/O tests and owned-resource teardown. Keep unexecuted combinations marked
“not tested.” No guest has been exercised for this section.
