package cron

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

var macros = map[string]bool{"@hourly": true, "@daily": true, "@midnight": true, "@weekly": true, "@monthly": true, "@yearly": true, "@annually": true, "@reboot": true}

var fields = []struct {
	name     string
	min, max int
	names    []string
}{
	{"minute", 0, 59, nil},
	{"hour", 0, 23, nil},
	{"day of month", 1, 31, nil},
	{"month", 1, 12, []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{"day of week", 0, 7, []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
}

// ValidateSchedule accepts the five-field cron syntax (numbers, *, ranges,
// lists, steps, month/day names) or a macro such as @daily, with ranges
// checked, so a typo is reported here instead of being dropped by cron.
func ValidateSchedule(s string) error {
	s = strings.TrimSpace(s)
	if macros[strings.ToLower(s)] {
		return nil
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return domains.Invalid(fmt.Sprintf("schedule %q needs 5 fields (minute hour day month weekday) or a macro like @daily", truncate(s, 60)))
	}
	for i, field := range f {
		spec := fields[i]
		for _, part := range strings.Split(field, ",") {
			if err := validPart(part, spec.min, spec.max, spec.names); err != nil {
				return domains.Invalid(fmt.Sprintf("schedule %s field %q: %v", spec.name, field, err))
			}
		}
	}
	return nil
}

func validPart(p string, min, max int, names []string) error {
	rng, step, hasStep := strings.Cut(p, "/")
	if hasStep {
		n, err := strconv.Atoi(step)
		if err != nil || n < 1 || n > max {
			return fmt.Errorf("bad step %q", step)
		}
	}
	if rng == "*" {
		return nil
	}
	lo, hi, isRange := strings.Cut(rng, "-")
	a, err := value(lo, min, max, names)
	if err != nil {
		return err
	}
	if isRange {
		b, err := value(hi, min, max, names)
		if err != nil {
			return err
		}
		if b < a {
			return fmt.Errorf("range %s is backwards", rng)
		}
	} else if hasStep {
		return fmt.Errorf("a step needs * or a range")
	}
	return nil
}

func value(s string, min, max int, names []string) (int, error) {
	for i, n := range names {
		if strings.EqualFold(s, n) {
			return i + min, nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("%q is not between %d and %d", s, min, max)
	}
	return n, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
