package ublk

import (
	"github.com/ehrlich-b/go-ublk/internal/interfaces"
	"github.com/ehrlich-b/go-ublk/internal/queue"
)

// DispatchMode selects handler scheduling when DeviceParams.Inline is false.
// The nondefault modes are experimental, with no compatibility promise before v1.
type DispatchMode = queue.DispatchMode

// NonBlockingDeclarer is an optional Backend or Handler declaration permitting
// automatic inline dispatch. True promises prompt return for every operation,
// without waiting for external I/O or request completion. Asynchronous completion
// is allowed. The declaration is sampled once per engine; false or absence keeps
// goroutine dispatch. An incorrect true declaration can stall a queue indefinitely.
//
// Experimental: no compatibility promise before v1.
type NonBlockingDeclarer = interfaces.NonBlockingDeclarer

const (
	// DispatchGoroutine launches a goroutine per request and is the default.
	DispatchGoroutine = queue.DispatchGoroutine
	// DispatchPool reuses QueueDepth handler goroutines per queue. Workers
	// share a buffered handoff without allocating a job for each request.
	// Experimental: no compatibility promise before v1.
	DispatchPool = queue.DispatchPool
	// DispatchAuto runs declared nonblocking handlers inline, otherwise on a
	// goroutine per request. User-copy engines retain goroutine dispatch.
	// Experimental: no compatibility promise before v1.
	DispatchAuto = queue.DispatchAuto
	// DispatchAdaptive runs declared nonblocking handlers inline only when the
	// engine has one ready request and no other handler in flight. Crowded CQE
	// batches and undeclared handlers use a goroutine per request. It never
	// speculatively calls an arbitrary blocking handler on the queue thread.
	// Experimental: no compatibility promise before v1.
	DispatchAdaptive = queue.DispatchAdaptive
)
