package ublk

import (
	"errors"
	"sync"
	"testing"
)

func TestDeviceFinishFirstResultWins(t *testing.T) {
	first := errors.New("first completion")
	later := errors.New("later completion")
	for _, initial := range []error{nil, first} {
		d := &Device{done: make(chan struct{})}
		d.finish(initial)
		select {
		case <-d.Done():
		default:
			t.Fatal("first finish did not close Done")
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; d.finish(later) }()
		}
		close(start)
		wg.Wait()
		if got := d.Err(); got != initial {
			t.Fatalf("first result replaced: got=%v want=%v", got, initial)
		}
	}
	d := &Device{done: make(chan struct{})}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; d.finish(first) }()
	}
	close(start)
	wg.Wait()
	select {
	case <-d.Done():
	default:
		t.Fatal("concurrent finish did not close Done")
	}
	if d.Err() != first {
		t.Fatalf("completion error not published: %v", d.Err())
	}
}
