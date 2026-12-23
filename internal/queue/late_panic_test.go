package queue

import (
	"sync"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

type panicLog struct {
	once sync.Once
	seen chan struct{}
}

func (l *panicLog) Printf(string, ...any) { l.once.Do(func() { close(l.seen) }) }
func (l *panicLog) Debugf(string, ...any) {}

// A handler that panics after completing its request must not touch the next
// delivery on the same tag, which may already be in another handler's hands.
func TestPanicAfterCompleteLeavesNextDelivery(t *testing.T) {
	for _, mode := range []dispatchCase{{name: "goroutine"}, {name: "pool", dispatch: DispatchPool}} {
		t.Run(mode.name, func(t *testing.T) {
			// Depth 2 gives the pool a second worker for the reused tag.
			k := newFakeKernel(t, 2, testBufSize)
			serving := make(chan struct{})
			release := make(chan struct{})
			panicked := make(chan struct{})
			second := make(chan any, 1)
			log := &panicLog{seen: panicked}
			h := HandlerFunc(func(r *Request) {
				if r.Offset == 0 {
					r.Complete(nil)
					<-serving
					panic("late panic")
				}
				close(serving)
				<-release
				defer func() { second <- recover() }()
				r.Complete(nil)
			})
			startEngineConfig(t, k, h, mode, func(cfg *engineConfig) { cfg.logger = log })
			k.inject(0, fkReq{op: uapi.UBLK_IO_OP_WRITE, nr: 8, id: 1})
			k.waitCommits(1, 5*time.Second)
			k.inject(0, fkReq{op: uapi.UBLK_IO_OP_WRITE, sector: 8, nr: 8, id: 2})
			select {
			case <-panicked: // recovery has logged; give it time to finish
			case <-time.After(5 * time.Second):
				t.Fatal("first handler never panicked")
			}
			time.Sleep(50 * time.Millisecond)
			if c, _ := k.snapshot(); len(c) != 1 {
				t.Errorf("second delivery committed while its handler still held it: %+v", c[1:])
			}
			close(release)
			if p := <-second; p != nil {
				t.Errorf("second handler's Complete panicked: %v", p)
			}
			c := k.waitCommits(2, 5*time.Second)
			if c[1].id != 2 || c[1].result != 4096 {
				t.Errorf("second commit %+v, want id 2 result 4096", c[1])
			}
		})
	}
}
