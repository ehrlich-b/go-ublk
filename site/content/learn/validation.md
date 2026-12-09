---
title: "What the offline examples cover"
weight: 30
---

The [offline walkthrough](/learn/walkthrough/) exercises three storage backends
on a regular Linux filesystem:

- The file exporter tests reads, writes, flush and close against a regular file.
- The compression lab compares stored payload size and checks the bytes it reads.
- The snapshot playground checks which blocks changed in each writable fork.

These checks cover backend behavior. To validate I/O through the ublk driver,
use a disposable guest and follow the [real-device checklist](/learn/walkthrough/#guest-handoff-requirements-still-to-execute).
See [kernel qualification](/status/) for lib-ublk results and the
[Go compatibility matrix](/reference/matrix/) for go-ublk results.
