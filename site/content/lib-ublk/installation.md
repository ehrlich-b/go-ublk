---
title: "Installation and source verification"
weight: 10
---

Status **INCOMPLETE**, edition **2026-10-23**; source version **unresolved**.
No package manager, compiler, linker flag or install path is verified.

## Establish the version before installing

Obtain the maintainer's canonical URL and a full immutable commit. Capture the
license and any submodule/dependency revisions. Identify the build manifests and
public interface from that revision; do not choose a package with a similar name.
Candidate GitLab/GitHub URLs in the section index are failed discovery attempts,
not installation sources.

## Language and ABI verification

Inspect exported declarations and implementation files. Record language/compiler
requirements, generated interfaces, calling convention, symbol visibility,
packing/alignment, public structure sizes, version macros and ownership annotations
if present. If this is a C-compatible interface, compile a client against the
actual headers and link the exact artifact; inspect exported symbols and any
SONAME/version script. If it is not a C ABI, document its actual interface instead.
Header comments alone do not prove binary compatibility across releases.

## Installation receipt to produce

Record source/dependency hashes, toolchain and OS versions, configure/build/test
commands, installed artifacts and the complete client compile/link output. Pin
versions rather than installing “latest.” Run build-only work without devices;
reserve kernel execution for an authorized disposable guest. Until these steps
are executed, an installation command here would be speculation.

Continue with [contracts](/lib-ublk/contracts/) once the source is available.
