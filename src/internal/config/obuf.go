// Parsing and formatting of the client-output-buffer-limit directive: one
// hard/soft limit triple for each of the three client classes, in the form
// Redis 8.4 accepts and reports.

package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// OutputClass identifies a client class that has its own output buffer limit.
type OutputClass int

const (
	// ClassNormal is every ordinary client.
	ClassNormal OutputClass = iota
	// ClassReplica is a replica connection (Redis calls it "slave").
	ClassReplica
	// ClassPubSub is a client subscribed to channels or patterns.
	ClassPubSub
)

// OutputLimit is the limit for one client class. A zero value disables that
// part: Hard is a byte ceiling, Soft is a byte ceiling that only closes the
// client after it stays exceeded for SoftSeconds.
type OutputLimit struct {
	Hard, Soft  int64
	SoftSeconds int64
}

// OutputLimits holds one OutputLimit per OutputClass, indexed by class.
type OutputLimits [3]OutputLimit

// DefaultOutputLimits returns the Redis defaults.
func DefaultOutputLimits() OutputLimits {
	return OutputLimits{
		ClassNormal:  {},
		ClassReplica: {Hard: 256 << 20, Soft: 64 << 20, SoftSeconds: 60},
		ClassPubSub:  {Hard: 32 << 20, Soft: 8 << 20, SoftSeconds: 60},
	}
}

// ParseOutputLimits applies v, groups of "class hard soft seconds", on top of
// base and returns the result; classes v does not mention keep base's value.
// Class names are case-insensitive: normal, replica, slave, pubsub.
func ParseOutputLimits(base OutputLimits, v string) (OutputLimits, error) {
	f := strings.Fields(v)
	if len(f) == 0 || len(f)%4 != 0 {
		return base, errors.New("Wrong number of arguments in buffer limit configuration.")
	}
	out := base
	for i := 0; i < len(f); i += 4 {
		var class OutputClass
		switch strings.ToLower(f[i]) {
		case "normal":
			class = ClassNormal
		case "replica", "slave":
			class = ClassReplica
		case "pubsub":
			class = ClassPubSub
		default:
			return base, errors.New("Invalid client class specified in buffer limit configuration.")
		}
		hard, err1 := ParseMemory(f[i+1])
		soft, err2 := ParseMemory(f[i+2])
		secs, err3 := strconv.ParseInt(f[i+3], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || secs < 0 {
			return base, errors.New("Error in hard, soft or soft_seconds setting in buffer limit configuration.")
		}
		out[class] = OutputLimit{Hard: hard, Soft: soft, SoftSeconds: secs}
	}
	return out, nil
}

// String formats the limits as CONFIG GET reports them, with byte counts.
func (l OutputLimits) String() string {
	names := [3]string{"normal", "slave", "pubsub"}
	parts := make([]string, 0, 3)
	for i, n := range names {
		parts = append(parts, fmt.Sprintf("%s %d %d %d", n, l[i].Hard, l[i].Soft, l[i].SoftSeconds))
	}
	return strings.Join(parts, " ")
}

// defaultLimits backs OutputLimit for a Config whose limits were never set
// (one not made by Default). It is never modified.
var defaultLimits = DefaultOutputLimits()

// limits returns the current limits without copying them. The array behind
// the pointer is never modified once stored; CONFIG SET stores a new one.
func (c *Config) limits() *OutputLimits {
	if p := c.outputLimits.Load(); p != nil {
		return p
	}
	return &defaultLimits
}

// OutputLimits returns a copy of the current client output buffer limits.
// Paths that run per message read them once per call (PUBLISH, MONITOR) or
// use OutputLimit.
func (c *Config) OutputLimits() OutputLimits { return *c.limits() }

// OutputLimit returns the current limit of one class: one atomic load and
// an index, with no copy of the whole table. It is what the reply path and
// the replica feed call.
func (c *Config) OutputLimit(class OutputClass) OutputLimit { return c.limits()[class] }

// Limited reports whether the limit sets a hard or a soft ceiling. A class
// without one is never checked.
func (l OutputLimit) Limited() bool { return l.Hard > 0 || l.Soft > 0 }
