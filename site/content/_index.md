---
title: "Build block devices in userspace"
description: "ublk is a Linux driver that exposes a block device while your program handles the reads and writes."
---

Serve a disk from RAM, a file, or a backend you write yourself. Filesystems and
applications use a regular Linux block device while you build and debug the
storage logic in a userspace process.

The language quickstarts below are for lib-ublk, which is not public yet.
[go-ublk](/go-ublk/), written in pure Go, is available now.
