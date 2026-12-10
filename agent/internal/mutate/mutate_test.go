package mutate

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestApplyRunsInOrder(t *testing.T) {
	var log []string
	step := func(n string) Step {
		return Step{Desc: n, Do: func() error { log = append(log, "do "+n); return nil }, Undo: func() error { log = append(log, "undo "+n); return nil }}
	}
	if err := Apply([]Step{step("a"), step("b")}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(log, []string{"do a", "do b"}) {
		t.Errorf("%v", log)
	}
}

func TestFailureRollsBackCompletedStepsInReverse(t *testing.T) {
	var log []string
	ok := func(n string) Step {
		return Step{Desc: n, Do: func() error { log = append(log, "do "+n); return nil }, Undo: func() error { log = append(log, "undo "+n); return nil }}
	}
	noUndo := Step{Desc: "test", Do: func() error { log = append(log, "do test"); return nil }}
	boom := Step{Desc: "reload", Do: func() error { return errors.New("boom") }, Undo: func() error { log = append(log, "MUST NOT RUN"); return nil }}

	err := Apply([]Step{ok("a"), ok("b"), noUndo, boom, ok("never")})

	want := []string{"do a", "do b", "do test", "undo b", "undo a"}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("log %v want %v", log, want)
	}
	var me *Error
	if !errors.As(err, &me) || me.Step != "reload" || !reflect.DeepEqual(me.RolledBack, []string{"b", "a"}) {
		t.Fatalf("bad error: %#v", err)
	}
	if IsIncomplete(err) {
		t.Error("rollback was complete")
	}
}

func TestIncompleteRollbackIsReported(t *testing.T) {
	bad := Step{Desc: "a", Do: func() error { return nil }, Undo: func() error { return errors.New("undo failed") }}
	boom := Step{Desc: "b", Do: func() error { return errors.New("boom") }}

	err := Apply([]Step{bad, boom})
	if !IsIncomplete(err) || !strings.Contains(err.Error(), "ROLLBACK INCOMPLETE") {
		t.Fatalf("got %v", err)
	}
}
