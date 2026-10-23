---
title: "Validation coverage and completion status"
weight: 30
---

Edition **2026-10-23**. The site is local build content; it has not been published.
The check implementations and pinned tools live in `scripts/desk/`, with Make
entry points `desk-docs-check` and `desk-tutorial-check`.

## What desk-docs-check proves

The check uses the exact Go/Python/Hugo versions in toolchain.json. It verifies
module checksums, builds the complete shipped example programs with cgo disabled,
runs device-free loop/compression/snapshot package tests, and runs both offline
demonstrations into a caller-selected output directory outside the checkout.
Hugo builds the existing site and check-links.py validates generated local links,
fragments and duplicate IDs. External links are not recursively validated.

It inventories every fenced snippet in all site Markdown and compiles every
complete Go program among them with the current pinned source. Contextual Go
fragments need their containing API context; shell recipes can contain operational
device instructions. They are recorded as unexecuted, not passed. This is a
coverage limitation relative to “compile/run every code example.” The complete
shipped examples supply the actual runnable integration sources for this edition.
The kernel-serving examples are built only; their device-creating entry points
are never run. The check fails if the known complete-program inventory changes
without an explicit audit. It also syntax-checks fenced shell snippets without
executing them.

## What remains INCOMPLETE

| Item | Missing evidence | Current behavior |
|---|---|---|
| lib-ublk pitch and deep API guide | Canonical source, revision, public interface and compiled client | Explicit unknowns on every library page |
| Full snippet execution | Contextual fragments and operational recipes | Inventory says unexecuted |
| Real-device walkthrough | Existing disposable guest identity, owned scratch device, observed read/write/flush and teardown transcript | desk-tutorial-check exits nonzero |
| Independent assessment | Normal assessment receipt of source and walkthrough evidence | No receipt asserted |

The tutorial's request table is a worked explanation. Offline test output and
lab receipts are backend evidence. Neither is an end-to-end guest transcript.
The machine-readable source status in `scripts/desk/source-status.json` keeps
these gaps visible to acceptance commands. An INCOMPLETE check must not be turned
into a success merely by setting a flag; the missing implementation and evidence
must actually be supplied and assessed.
