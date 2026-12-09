// Package audit writes one JSON line per agent operation.
package audit

import (
	"encoding/json"
	"io"
	"sync"
	"time"
)

type Entry struct {
	Time   time.Time `json:"time"`
	Op     string    `json:"op"`
	Args   any       `json:"args,omitempty"`
	UID    int       `json:"peer_uid"`
	Result string    `json:"result"` // ok | denied | error
	Error  string    `json:"error,omitempty"`
}

type Logger struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func New(w io.Writer) *Logger { return &Logger{enc: json.NewEncoder(w)} }

func (l *Logger) Log(e Entry) {
	e.Time = time.Now().UTC()
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.enc.Encode(e)
}
