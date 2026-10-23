---
title: "Kernel compatibility at this revision"
weight: 51
---

Scope: **b04d520**, edition **2026-10-23**. go-ublk uses ioctl-encoded commands;
Linux **6.4** is its minimum protocol baseline. ublk's initial mainline presence
in Linux 6.0 does not mean this library runs there. The checked-in
[kernel version history](/guide/kernel-versions/) records header additions,
while the [matrix](/reference/matrix/) records previous test executions. Neither
is evidence that this documentation exercise ran a guest.

## Choose capabilities, then verify them

Probe reports capabilities, but it is a real control-device operation: keep it
out of a device-free build. In a disposable guest, capture the probe result,
requested flags, accepted flags, returned queue geometry and actual parameter
blocks. Treat an unsupported required option as a startup failure. Never turn
off a durability requirement to make startup succeed.

Ordinary copy-mode Backend operation avoids optional buffer-registration modes.
ZeroCopyBackend's file path needs the working zero-copy protocol (6.15+ in the
source contract), valid file bounds and a descriptor that remains open. Batch,
shared memory, integrity, zoning and recovery have distinct requirements; consult
[features](/guide/features/) and the relevant guide chapter. A newer build header
does not grant the running kernel a feature.

## Kernel and deployment are separate axes

Record the exact distribution kernel build, architecture, page size, configuration
including CONFIG_BLK_DEV_UBLK, module availability and any backports. io_uring can
also be restricted by security policy. Permission denial is different from a
missing feature. Unprivileged operation has its own ownership/device-path rules;
read [unprivileged devices](/guide/unprivileged/).

The existing [known kernel issues](/guide/kernel-bugs/) describe reported crashes
and workarounds from prior work. Check the exact build against that evidence,
rather than treating a distribution family or version range as blanket approval.
Do not reproduce suspected kernel failures on a shared machine.

## Compatibility receipt

For each release candidate save source SHA, compiler, dependency checksums,
kernel build/configuration, requested/accepted parameters, conformance output,
cleanup results and any dmesg failures. State “not tested” for an unexecuted
combination. A unit test against a fake kernel verifies userspace state handling;
it does not upgrade an untested real-kernel combination to supported.
