// Tests for the parameter descriptions tools read through Info and Names.

package config

import (
	"slices"
	"testing"
)

// TestConfig_Info checks the kind, bounds, options and flags Info reports
// for parameters registered each way, and that an unknown name is absent.
func TestConfig_Info(t *testing.T) {
	c := Default()
	for _, tc := range []struct {
		name string
		kind ParamKind
		min  int64
		max  int64
	}{
		{"maxmemory", KindMemory, 0, 0},
		{"maxmemory-samples", KindInt, 1, 64},
		{"appendonly", KindBool, 0, 0},
		{"cluster-enabled", KindBool, 0, 0},
		{"port", KindInt, 0, 65535},
		{"save", KindText, 0, 0},
		{"appendfsync", KindEnum, 0, 0},
	} {
		info, ok := c.Info(tc.name)
		if !ok || info.Kind != tc.kind || info.Min != tc.min || info.Max != tc.max {
			t.Errorf("Info(%q) = %+v %v, want kind %v [%d, %d]", tc.name, info, ok, tc.kind, tc.min, tc.max)
		}
	}
	if info, _ := c.Info("maxmemory-policy"); !slices.Contains(info.Options, "allkeys-lru") || len(info.Options) != 8 {
		t.Errorf("maxmemory-policy options: %v", info.Options)
	}
	if info, _ := c.Info("shards"); info.Mutable {
		t.Error("shards is mutable")
	}
	if info, _ := c.Info("dir"); !info.Protected {
		t.Error("dir is not protected")
	}
	if info, _ := c.Info("latency-monitor-threshold"); !info.Ignored || !info.Mutable {
		t.Errorf("latency-monitor-threshold: %+v", info)
	}
	if info, _ := c.Info("maxmemory"); info.Ignored {
		t.Error("maxmemory is ignored")
	}
	if _, ok := c.Info("no-such-setting"); ok {
		t.Error("Info found an unknown name")
	}
	// Info hands out a copy of the options.
	info, _ := c.Info("appendfsync")
	info.Options[0] = "changed"
	if again, _ := c.Info("appendfsync"); again.Options[0] != "always" {
		t.Errorf("options aliased: %v", again.Options)
	}
}

// TestConfig_Names checks prefix listing, sorting and that rename-command
// is left out.
func TestConfig_Names(t *testing.T) {
	c := Default()
	got := c.Names("slowlog-")
	if !slices.Equal(got, []string{"slowlog-log-slower-than", "slowlog-max-len"}) {
		t.Errorf("Names(slowlog-) = %v", got)
	}
	all := c.Names("")
	if slices.Contains(all, "rename-command") || !slices.IsSorted(all) || !slices.Contains(all, "maxmemory") {
		t.Errorf("Names() = %d names, sorted %v", len(all), slices.IsSorted(all))
	}
}
