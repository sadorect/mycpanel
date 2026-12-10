// Package mutate applies an ordered list of host changes with rollback.
// See "Write operations" in docs/ARCHITECTURE.md.
package mutate

import (
	"errors"
	"fmt"
	"strings"
)

// Step is one host change. Undo may be nil for steps with nothing to undo
// (e.g. a config test) or that are irreversible (which must come last).
type Step struct {
	Desc string
	Do   func() error
	Undo func() error
}

// Error reports which step failed and how the rollback went.
type Error struct {
	Step       string
	Err        error
	RolledBack []string
	UndoErrors []string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("step %q failed: %v", e.Step, e.Err)
	if len(e.RolledBack) > 0 {
		msg += "; rolled back: " + strings.Join(e.RolledBack, ", ")
	}
	if len(e.UndoErrors) > 0 {
		msg += "; ROLLBACK INCOMPLETE: " + strings.Join(e.UndoErrors, "; ")
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// Descriptions lists the steps, for dry runs and audit.
func Descriptions(steps []Step) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Desc
	}
	return out
}

// Apply runs steps in order. On the first failure it undoes the completed
// steps in reverse order and returns an *Error.
func Apply(steps []Step) error {
	for i, s := range steps {
		if err := s.Do(); err != nil {
			me := &Error{Step: s.Desc, Err: err}
			for j := i - 1; j >= 0; j-- {
				if steps[j].Undo == nil {
					continue
				}
				if uerr := steps[j].Undo(); uerr != nil {
					me.UndoErrors = append(me.UndoErrors, steps[j].Desc+": "+uerr.Error())
				} else {
					me.RolledBack = append(me.RolledBack, steps[j].Desc)
				}
			}
			return me
		}
	}
	return nil
}

// IsIncomplete reports whether a rollback left the host partially changed.
func IsIncomplete(err error) bool {
	var me *Error
	return errors.As(err, &me) && len(me.UndoErrors) > 0
}
