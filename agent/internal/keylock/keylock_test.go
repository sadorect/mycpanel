package keylock

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLocks(t *testing.T) {
	var l Locks
	a, err := l.Lock(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	// another key does not wait
	b, err := l.Lock(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	b()
	// the same key does, and gives up with its context
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.Lock(ctx, "a"); err == nil {
		t.Fatal("locked twice")
	}
	a()
	n := 0
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, _ := l.Lock(context.Background(), "a")
			n++
			u()
		}()
	}
	wg.Wait()
	if n != 50 || len(l.m) != 0 {
		t.Fatalf("n=%d, %d keys left", n, len(l.m))
	}
}
