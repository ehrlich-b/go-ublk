package ublk

import (
	"context"
	"sync"
	"testing"
)

func TestLifecycleConcurrentReceiptPublication(t *testing.T) {
	for _, operation := range []string{"START_DEV", "DEL_DEV"} {
		t.Run(operation, func(t *testing.T) {
			d, l := newLifecycleFixture(t, operation == "START_DEV")
			if operation == "DEL_DEV" {
				if err := d.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				l.deletePending = &lifecycleReply{op: operation, id: 7, done: make(chan struct{})}
				l.deleteReply = l.deletePending
				_ = d.Close()
			} else {
				_ = d.Start(context.Background())
			}
			pending := l.startPending
			if operation == "DEL_DEV" {
				pending = l.deletePending
			}
			var workers sync.WaitGroup
			begin := make(chan struct{})
			workers.Add(3)
			go func() { defer workers.Done(); <-begin; pending.finish(nil, true) }()
			for i := 0; i < 2; i++ {
				go func() {
					defer workers.Done()
					<-begin
					for j := 0; j < 16; j++ {
						if operation == "START_DEV" {
							_ = d.Start(context.Background())
						} else {
							_ = d.Close()
						}
						_ = d.State()
						_ = d.Err()
					}
				}()
			}
			close(begin)
			workers.Wait()
			pending.awaitRetirement(t)
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			if l.starts != 1 || l.stops != 1 || l.deletes != 1 || l.owners != 0 || l.mappedBytes != 0 || d.charFd != -1 {
				t.Fatal("concurrent reconciliation duplicated a command or lost resources")
			}
		})
	}
}
