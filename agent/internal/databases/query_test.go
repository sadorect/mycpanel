package databases

import (
	"context"
	"testing"
	"time"
)

// slowEngine answers a statement when told to.
type slowEngine struct {
	*fakeEngine
	started chan string
	finish  chan struct{}
}

func (s *slowEngine) query(ctx context.Context, rec *Record, sql string, _ int) ([]ResultSet, error) {
	if sql != "slow" {
		return nil, nil
	}
	s.started <- rec.Name
	select {
	case <-s.finish:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (s *slowEngine) dropTempLogins(context.Context) {}

func TestASlowStatementHoldsUpOnlyItsOwnDatabase(t *testing.T) {
	m, f := newManager(t)
	for n, owner := range map[string]string{"shop_a": "shop", "alice_b": "alice"} {
		if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: owner, Name: n, Password: "correct-horse-battery-staple"}); err != nil {
			t.Fatal(err)
		}
	}
	e := &slowEngine{fakeEngine: f, started: make(chan string, 2), finish: make(chan struct{})}
	m.Engines["mysql"] = e
	run := func(ctx context.Context, db, sql string) error {
		_, err := m.Query(ctx, QuerySpec{Engine: "mysql", Name: db, SQL: sql})
		return err
	}
	done := make(chan error, 1)
	go func() { done <- run(context.Background(), "shop_a", "slow") }()
	<-e.started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := run(ctx, "alice_b", "quick"); err != nil {
		t.Errorf("another database had to wait: %v", err)
	}
	if _, err := m.Create(CreateSpec{Engine: "mysql", Owner: "alice", Name: "alice_c", Password: "correct-horse-battery-staple"}); err != nil {
		t.Errorf("creating a database: %v", err)
	}
	// the same database: one at a time
	short, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if err := run(short, "shop_a", "quick"); err == nil {
		t.Error("two statements in one database at once")
	}
	close(e.finish)
	if err := <-done; err != nil {
		t.Error(err)
	}
	if err := run(ctx, "shop_a", "quick"); err != nil {
		t.Errorf("after the slow one: %v", err)
	}
}

func TestLoginsInUseAreNotLeftovers(t *testing.T) {
	n := tempName()
	if !leftover(n) || leftover("shop_wp") || leftover("mcq_short") {
		t.Error("leftover")
	}
	liveLogins.Store(n, true)
	defer liveLogins.Delete(n)
	if leftover(n) {
		t.Error("a login in use would be dropped")
	}
}
