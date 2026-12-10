package domains

import "errors"

// Kind classifies errors so the HTTP layer can pick a status code.
type Kind int

const (
	KindInvalid  Kind = iota + 1 // 400
	KindConflict                 // 409
	KindNotFound                 // 404
)

type Error struct {
	Kind Kind
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func invalid(msg string) error  { return &Error{KindInvalid, msg} }
func conflict(msg string) error { return &Error{KindConflict, msg} }
func notFound(msg string) error { return &Error{KindNotFound, msg} }

// ConfigTestError means the web server rejected the generated config. The
// change was rolled back; Output is the tool's own explanation.
type ConfigTestError struct{ Output string }

func (e *ConfigTestError) Error() string { return "web server config test failed: " + e.Output }

func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

// Exported constructors so sibling packages (databases) share the same
// error kinds and HTTP status mapping.
func Invalid(msg string) error  { return invalid(msg) }
func Conflict(msg string) error { return conflict(msg) }
func NotFound(msg string) error { return notFound(msg) }
