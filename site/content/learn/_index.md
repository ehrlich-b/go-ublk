---
title: "Learn ublk"
weight: 5
---

Read [one request, end to end](/learn/one-request/) before choosing a library.
Then try the [offline walkthrough](/learn/walkthrough/) using the existing
file, compressed RAM and snapshot examples. It does not create a block device.

Choose [go-ublk](/go-ublk/pitch/) for the verified Go API at source revision
`b04d520a3f0fb6e4ddd825d52d78776f594a43a1`. The separate
[lib-ublk](/lib-ublk/), which is not public yet, is a universal C ABI for applications in any language. The [technical guide](/guide/) remains the
reference for the protocol; these lessons connect its chapters into a sequence.

Documentation edition: **2026-10-23**, source baseline **b04d520**. Installation
instructions distinguish the module's Go 1.25 minimum from the exact Go 1.27.3
compiler used to reproduce the source build. Kernel protocol examples
in this lesson use Linux **v6.12**, without implying newer features are absent.

Continue to the [technical guide](/guide/), then [choose a tool](/learn/choose/) and follow its example.
