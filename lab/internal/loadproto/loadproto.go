// Package loadproto is the JSON-line protocol between a load container
// (distcache-lab load) and the lab: the load engine writes one Message per
// line to its standard output and the lab decodes them from the container's
// log stream.
package loadproto

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Message types.
const (
	TypeProgress = "progress"
	TypeSample   = "sample"
	TypeResult   = "result"
	TypeError    = "error"
)

// Phases of a load. A vector load has ingest, catch-up (with replicas),
// recall and search; a KV load with replicas a catch-up after the
// redis-benchmark output.
const (
	PhaseIngest = "ingest"
	PhaseRecall = "recall"
	PhaseSearch = "search"
	// PhaseCatchUp is the replicas' catch-up after the writes; its result
	// carries CatchUpMs.
	PhaseCatchUp = "catchup"
)

// Message is one line of the protocol. Type is one of the Type* constants;
// Phase, when set, is one of the Phase* constants. Latencies are in
// microseconds.
type Message struct {
	Type          string  `json:"type"`
	Phase         string  `json:"phase,omitempty"`
	Clients       int     `json:"clients,omitempty"`
	Second        int     `json:"second,omitempty"`
	Ops           int64   `json:"ops,omitempty"`
	Errors        int64   `json:"errors,omitempty"`
	Done          int64   `json:"done,omitempty"`
	Total         int64   `json:"total,omitempty"`
	P50us         int64   `json:"p50_us,omitempty"`
	P99us         int64   `json:"p99_us,omitempty"`
	P999us        int64   `json:"p999_us,omitempty"`
	Recall        float64 `json:"recall,omitempty"`
	IngestSeconds float64 `json:"ingest_seconds,omitempty"`
	QPS           float64 `json:"qps,omitempty"`
	CatchUpMs     float64 `json:"catch_up_ms,omitempty"`
	Err           string  `json:"err,omitempty"`
}

// maxLine bounds one protocol line; messages are far smaller.
const maxLine = 1 << 20

// Encode writes m to w as one line of JSON.
func Encode(w io.Writer, m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// Decode reads messages from r, one per line, and calls fn for each in order
// until r ends. Blank lines are skipped. A line that is not a JSON object is
// an error naming its line number, as is a line over 1 MiB; an error from fn stops decoding and is
// returned unchanged.
func Decode(r io.Reader, fn func(Message) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), maxLine)
	n := 1
	for ; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m Message
		if line[0] != '{' {
			return fmt.Errorf("loadproto: line %d: not a JSON object", n)
		}
		if err := json.Unmarshal(line, &m); err != nil {
			return fmt.Errorf("loadproto: line %d: %w", n, err)
		}
		if err := fn(m); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("loadproto: line %d: longer than %d bytes", n, maxLine)
		}
		return fmt.Errorf("loadproto: line %d: %w", n, err)
	}
	return nil
}
