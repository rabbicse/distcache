// Tests for the load JSON-line protocol.
package loadproto

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestLoadproto_RoundTrip(t *testing.T) {
	in := []Message{
		{Type: TypeSample, Phase: PhaseSearch, Clients: 8, Second: 3, Ops: 1000, P50us: 200, P99us: 1234, P999us: 5000},
		{Type: TypeResult, Phase: PhaseRecall, Recall: 0.97},
	}
	var buf bytes.Buffer
	for _, m := range in {
		if err := Encode(&buf, m); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(buf.String(), "\n"); n != 2 {
		t.Fatalf("encoded %d lines, want 2: %q", n, buf.String())
	}
	var got []Message
	if err := Decode(&buf, func(m Message) error {
		got = append(got, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, in) {
		t.Fatalf("got %+v, want %+v", got, in)
	}
}

func TestLoadproto_BadLine(t *testing.T) {
	err := Decode(strings.NewReader("{\"type\":\"sample\"}\nnot json\n"), func(Message) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want one naming line 2", err)
	}
}

func TestLoadproto_CallbackErrorUnchanged(t *testing.T) {
	stop := errors.New("stop")
	err := Decode(strings.NewReader("{\"type\":\"progress\"}\n{\"type\":\"progress\"}\n"), func(Message) error { return stop })
	if err != stop {
		t.Fatalf("err = %v, want the callback's error unchanged", err)
	}
}

func TestLoadproto_OverlongLineNamesLine(t *testing.T) {
	in := "{\"type\":\"sample\"}\n{\"type\":\"sample\"}\n" + strings.Repeat("x", maxLine+10) + "\n"
	err := Decode(strings.NewReader(in), func(Message) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("err = %v, want one naming line 3", err)
	}
}
