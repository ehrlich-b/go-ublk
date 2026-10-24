---
title: "Validation coverage and completion status"
weight: 30
---

Edition **2026-10-23**. The site is local build content; it has not been published.
The check implementations and pinned tools live in `scripts/desk/`, with Make
entry points `desk-docs-check` and `desk-tutorial-check`.

## What the go-ublk scope proves

Run `make desk-docs-check DOCS_SCOPE=go-ublk HUGO=/absolute/path/to/hugo` from
the repository root. `DESK_OUT` selects an output directory outside the checkout.
The equivalent script flag is `--scope go-ublk`. The default full scope remains
INCOMPLETE because canonical lib-ublk source, guest execution and an independent
receipt are absent. The separate guest command also remains nonzero.

The check uses the exact Go/Python/Hugo versions in toolchain.json, verifies module
checksums and builds every shipped example with cgo disabled. It inventories
**every tracked Markdown code fence**, including the site, READMEs, contributor
illustrations and VM recipes. Each entry records file/line, language, source
SHA-256, role, execution status, actual command, exit and log. New, changed or
unclosed fences fail until their classification and oracle have been audited in
`scripts/desk/examples.json`; updating a hash alone does not supply an oracle.

Runnable shell examples are extracted verbatim and executed with fail-fast shell
options. Runnable Go fragments are inserted verbatim into the explicit harnesses
in `scripts/desk/fixtures/`, then compiled and executed. Harness hashes are in the
report. Backend interface and Options excerpts are checked against the actual API;
the descriptor accessor uses a scratch file; the file backend executes a fixed
4096-byte write at offset 8192, Sync, matching read, EOF zero-fill, discard and
close/error checks. This is a backend trace, not a kernel-originated request trace.

The source-build commands and backend package tests run, as do both independent
copies of the compression and snapshot examples. The checker asserts the fixed
phase names, zero mismatches and discarded-disk hash in compression receipts; it
asserts exact changed-block sets and zero live payload after snapshot close.
Timing and allocation fields already present in the labs are not performance
claims or acceptance thresholds. Local importing clients explicitly replace the
module with this checkout; public module resolution is not claimed. The changelog
diagnostic uses a clearly synthetic saved input, not a statement about this host.

Kernel-serving Go programs are compiled but their mains stay **UNRUN**. Lifecycle
fragments, guest recipes, C UAPI/pseudocode, systemd/udev configuration, sample logs
and intentionally invalid style illustrations are explicitly unrun reference
material. Signature skeletons with omitted storage logic are not implementations.
A syntax check never counts as execution. No devices, VM, module loading or kernel
test target is used. The six answered learner checkpoints and worked protocol
read/write/flush trace are checked and retained in the built site.

Hugo builds the site and check-links.py validates local links, fragments and
unique IDs. The output directory contains `report.json`, `snippet-inventory.json`,
`learner-walkthrough.json`, extracted sources, command logs, per-example receipts
and the local site. `LATEST` points to the most recent run. External links are not
recursively validated. `scripts/desk/test_docs_scope.py` exercises real failures
for bad Go, incorrect output, broken internal links and unclassified fences.

## What remains INCOMPLETE

| Item | Missing evidence | Current behavior |
|---|---|---|
| lib-ublk pitch and deep API guide | Canonical source, revision, public interface and compiled client | Explicit unknowns on every library page |
| Kernel and reference excerpts | Device execution or complete containing implementation | Explicit UNRUN entries; excluded from the offline runnable set |
| Real-device walkthrough | Existing disposable guest identity, owned scratch device, observed read/write/flush and teardown transcript | desk-tutorial-check exits nonzero |
| Independent assessment | Normal assessment receipt of source and walkthrough evidence | No receipt asserted |

The tutorial's request table is a worked explanation. Offline test output and
lab receipts are backend evidence. Neither is an end-to-end guest transcript.
The machine-readable source status in `scripts/desk/source-status.json` keeps
these gaps visible to acceptance commands. An INCOMPLETE check must not be turned
into a success merely by setting a flag; the missing implementation and evidence
must actually be supplied and assessed.
