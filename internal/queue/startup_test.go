package queue

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestQueuePoolStartupFailureClosesUnstartedWorkers(t *testing.T) {
	testQueueStartupFailure(t, dispatchCase{name: "pool", dispatch: DispatchPool})
}

func TestQueueStartupFailureClosesAutoDispatch(t *testing.T) {
	for _, mode := range dispatchCases {
		if mode.dispatch == DispatchAuto || mode.dispatch == DispatchAdaptive {
			t.Run(mode.name, func(t *testing.T) { testQueueStartupFailure(t, mode) })
		}
	}
}

func testQueueStartupFailure(t *testing.T, mode dispatchCase) {
	t.Helper()
	for failAt, name := range []string{"first-engine", "second-engine", "last-engine"} {
		t.Run(name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "descriptors")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = file.Close() })
			if err := file.Truncate(int64(os.Getpagesize())); err != nil {
				t.Fatal(err)
			}
			calls := 0
			injected := errors.New("fake io_uring setup failure")
			q, err := NewQueue(QueueConfig{
				NumQueues: 1, Capacity: 8192, LogicalBlockSize: 512,
				Depth: 3, Threads: 3, MaxIOSize: 4096,
				CharFd: int(file.Fd()), ZeroCopyFile: -1,
				Handler:  mode.handler(HandlerFunc(func(h *Request) { h.Complete(nil) })),
				Dispatch: mode.dispatch,
				newRing: func(uint32) (ring, error) {
					index := calls
					calls++
					if index == failAt {
						return nil, injected
					}
					return newFakeKernel(t, 3, 4096), nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			all := append([]*engine(nil), q.engines...)
			// Bound the reproducer even if startup strands an unstarted pool.
			t.Cleanup(func() {
				for _, e := range all {
					e.stopDispatch()
				}
			})
			if err := q.Start(); !errors.Is(err, injected) {
				t.Fatalf("Start: %v", err)
			}
			q.Abandon()
			// Allow the engine's one-second kernel wait and scheduler overhead.
			if !q.Wait(5 * time.Second) {
				t.Fatal("started engines did not drain")
			}
			waitDone(t, all[failAt])
			if err := q.Close(); err != nil {
				t.Fatal(err)
			}
			if err := q.Close(); err != nil {
				t.Fatalf("repeated Close: %v", err)
			}
			for i, e := range all {
				if mode.dispatch == DispatchPool && !e.workClosed {
					t.Errorf("engine %d: pool channel still open after Start failed and Close succeeded", i)
				}
				if mode.dispatch != DispatchPool && e.work != nil {
					t.Errorf("engine %d: automatic dispatch allocated pool workers", i)
				}
			}
		})
	}
}

// TestQueuePrepare: a prepared queue has submitted nothing, so the kernel has
// no command of it; abandoned there it still finishes and frees its memory, and
// started it fetches every tag.
func TestQueuePrepare(t *testing.T) {
	for _, start := range []bool{false, true} {
		for _, mode := range dispatchCases {
			name := mode.name + "/abandoned"
			if start {
				name = mode.name + "/started"
			}
			t.Run(name, func(t *testing.T) {
				file, err := os.CreateTemp(t.TempDir(), "descriptors")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = file.Close() })
				if err := file.Truncate(int64(os.Getpagesize())); err != nil {
					t.Fatal(err)
				}
				var rings []*fakeKernel
				q, err := NewQueue(QueueConfig{
					NumQueues: 1, Capacity: 8192, LogicalBlockSize: 512,
					Depth: 2, Threads: 2, MaxIOSize: 4096,
					CharFd: int(file.Fd()), ZeroCopyFile: -1,
					Handler:  mode.handler(HandlerFunc(func(h *Request) { h.Complete(nil) })),
					Dispatch: mode.dispatch,
					newRing: func(uint32) (ring, error) {
						k := newFakeKernel(t, 2, 4096)
						rings = append(rings, k)
						return k, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				fetched := func() (n int) {
					for _, k := range rings {
						k.mu.Lock()
						for i := range k.tags {
							if k.tags[i].state != fkIdle {
								n++
							}
						}
						k.mu.Unlock()
					}
					return n
				}
				if err := q.Prepare(); err != nil {
					t.Fatal(err)
				}
				if n := fetched(); n != 0 {
					t.Fatalf("Prepare submitted %d fetches", n)
				}
				if start {
					if err := q.Start(); err != nil {
						t.Fatal(err)
					}
					if n := fetched(); n != 2 {
						t.Fatalf("Start left %d tags fetched, want 2", n)
					}
				}
				q.Abandon()
				if !q.Wait(5 * time.Second) {
					t.Fatal("engines did not exit")
				}
				if !start && fetched() != 0 {
					t.Fatal("an abandoned queue submitted fetches")
				}
				if err := q.Close(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
