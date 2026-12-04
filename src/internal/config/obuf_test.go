// Tests for ParseOutputLimits, OutputLimits.String and the config parameter.

package config

import "testing"

const defaultLimitText = "normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60"

// TestParseOutputLimits checks accepted and rejected client-output-buffer-limit values.
func TestParseOutputLimits(t *testing.T) {
	def := DefaultOutputLimits()
	if def.String() != defaultLimitText {
		t.Fatalf("defaults = %q", def.String())
	}
	if l, err := ParseOutputLimits(OutputLimits{}, defaultLimitText); err != nil || l != def {
		t.Fatalf("round trip: %v %v", l, err)
	}
	l, err := ParseOutputLimits(def, "pubsub 32mb 8mb 60")
	if err != nil || l != def {
		t.Fatalf("same values changed: %v %v", l, err)
	}
	l, err = ParseOutputLimits(def, "PubSub 1mb 512kb 10")
	if err != nil || l[ClassNormal] != def[ClassNormal] || l[ClassReplica] != def[ClassReplica] ||
		l[ClassPubSub] != (OutputLimit{1 << 20, 512 << 10, 10}) {
		t.Fatalf("pubsub only: %v %v", l, err)
	}
	l, err = ParseOutputLimits(def, "replica 1gb 0 0")
	if err != nil || l[ClassReplica] != (OutputLimit{Hard: 1 << 30}) || l[ClassPubSub] != def[ClassPubSub] {
		t.Fatalf("replica: %v %v", l, err)
	}
	for _, bad := range []string{"", "normal 1 2", "normal 1 2 3 4", "bogus 1 2 3", "normal -1 0 0", "normal 0 0 -5", "normal a 0 0", "normal 0 0 x"} {
		if _, err := ParseOutputLimits(def, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestOutputLimitsParam checks CONFIG-style get and set through the param table.
func TestOutputLimitsParam(t *testing.T) {
	c := Default()
	if got := c.OutputLimits().String(); got != defaultLimitText {
		t.Fatalf("default = %q", got)
	}
	if err := c.Set("client-output-buffer-limit", "normal 1mb 512kb 10", false); err != nil {
		t.Fatal(err)
	}
	if got := c.OutputLimits()[ClassNormal]; got != (OutputLimit{1 << 20, 512 << 10, 10}) {
		t.Fatalf("normal = %v", got)
	}
	if err := c.Set("client-output-buffer-limit", "normal 1 2", false); err == nil {
		t.Fatal("bad value accepted")
	}
	if got := c.OutputLimits()[ClassNormal].Hard; got != 1<<20 {
		t.Fatalf("failed set changed value: %d", got)
	}
}
