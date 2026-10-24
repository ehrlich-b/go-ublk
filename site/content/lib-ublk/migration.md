---
title: "Release and migration verification"
weight: 50
---

Status **INCOMPLETE**, edition **2026-10-23**, source version **unresolved**.
No release number, stability promise or ABI policy is verified for lib-ublk.

Obtain release notes and compare two immutable revisions of public declarations,
exports and implementation. Build a pinned client against both. If there is a
shared-library ABI, inspect SONAME/symbol versions and structure layout changes,
and test the supported old-client/new-library combination. A successful rebuild
shows source compatibility only; it is not a binary compatibility guarantee.

Audit changes to callback concurrency, completion ownership, cancellation,
feature negotiation, default cache flags and error mapping. These can change
behavior without changing a function signature. Test migration using the same
backend workload and independent expected-byte model. Keep persistent format
migration separate from the userspace library upgrade.

For a running-device handoff, first establish whether the project implements
recovery and which replay mode it uses. Verify duplicate-safe writes, descriptor
ownership and stop/drain behavior in a disposable guest. Without that evidence,
no live upgrade or rollback recipe can be promised. Publish version-specific
commands only after the actual release policy and tests are available.
