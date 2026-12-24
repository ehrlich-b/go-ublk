# Launch drafts

## Show HN

**Title:** Show HN: go-ublk, a pure Go library for Linux userspace block devices

I built go-ublk to make it easier to implement a Linux block device in Go. You
provide a storage backend or request handler; the library handles the ublk and
io_uring interfaces without cgo. The repository includes an offline RAM snapshot
playground and examples for actual devices.

The API is pre-1.0, kernel support varies, and the offline demo does not prove
recovery or durability. The [documentation](https://ublk.ehrlich.dev/) explains
the design and [benchmark methodology](https://ublk.ehrlich.dev/go-ublk/performance/).
Source: https://github.com/ehrlich-b/go-ublk

## r/golang

**Title:** go-ublk: building Linux userspace block devices in Go

I've been working on a pure Go library for Linux ublk. A backend implements
read, write, size, flush and close; a lower-level handler can handle requests
directly. The library uses io_uring without cgo. There's a device-free snapshot
example to explore before trying a real device.

It's pre-1.0, and actual devices depend on kernel features and privileges. I'd
welcome feedback on the API and examples: https://github.com/ehrlich-b/go-ublk
