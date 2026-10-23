---
title: "Diagnostics and troubleshooting requirements"
weight: 40
---

Status **INCOMPLETE**, edition **2026-10-23**, source version **unresolved**.
No lib-ublk logging flag, error enum or diagnostic command is verified.

Separate build/link failure, control-plane failure, data corruption, persistence
failure and teardown failure. First capture exact tools, source/dependency hashes
and the original error. Once source is available, map those boundaries onto its
actual logging hooks and error returns; do not invent an environment variable or
call a different project's CLI and label it lib-ublk.

For request corruption capture byte offset, length, operation/flags, queue/tag
identity and an independent expected-byte history. Inspect buffer lifetimes and
storage metadata locks. For a hang, capture worker stacks and unfinished
requests before terminating the server. For persistence loss, compare negotiated
cache policy with observed flush/FUA calls and backend persistence results.
Readback from cache is insufficient proof of durability.

In a disposable guest, cleanup must target only the device allocated by the
current run and preserve evidence on error. Global device deletion and process
name kills are unsuitable tutorial cleanup. Actual diagnostic commands remain
pending until the canonical implementation and a guest execution path are known.
