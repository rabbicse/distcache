package config

import (
	"errors"
	"strings"
	"testing"
)

// Module parameters registered for these tests, as a module type would from
// its init function.
var (
	testModInt = RegisterModuleInt(ModuleIntParam{Name: "zz-test-size", Default: 100, Min: 1, Max: 1 << 30,
		Check: func(c *Config, v int64) error {
			if v == 13 {
				return errors.New("unlucky")
			}
			return nil
		}})
	testModFloat = RegisterModuleFloat(ModuleFloatParam{Name: "zz-test-rate", Default: 0.01, Min: 0, Max: 1,
		Adjust: func(v float64) float64 { return min(v, 0.25) }})
	testModString = RegisterModuleString(ModuleStringParam{Name: "zz-test-mode", Default: "auto",
		Check: func(v string) error {
			if v != "auto" && v != "off" {
				return errors.New("bad mode")
			}
			return nil
		}})
)

func TestModuleParamDefaults(t *testing.T) {
	c := Default()
	if testModInt.Get(c) != 100 || testModFloat.Get(c) != 0.01 || testModString.Get(c) != "auto" {
		t.Fatalf("defaults: %d %g %q", testModInt.Get(c), testModFloat.Get(c), testModString.Get(c))
	}
	got := map[string]string{}
	for _, kv := range c.Get("zz-test-*") {
		got[kv[0]] = kv[1]
	}
	want := map[string]string{"zz-test-size": "100", "zz-test-rate": "0.01", "zz-test-mode": "auto"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("CONFIG GET %s = %q, want %q", k, got[k], v)
		}
	}
	if !c.Mutable("zz-test-rate") {
		t.Error("module parameters must be settable at run time")
	}
}

func TestModuleParamSet(t *testing.T) {
	c := Default()
	ok := func(name, v, wantGet string) {
		t.Helper()
		if err := c.Set(name, v, false); err != nil {
			t.Fatalf("Set %s %s: %v", name, v, err)
		}
		if g := c.Get(name)[0][1]; g != wantGet {
			t.Fatalf("CONFIG GET %s = %q, want %q", name, g, wantGet)
		}
	}
	ok("zz-test-size", "200", "200")
	ok("zz-test-rate", "0.020", "0.020") // kept as given
	ok("zz-test-rate", "0.5", "0.25")    // adjusted
	ok("zz-test-mode", "off", "off")
	if testModInt.Get(c) != 200 || testModFloat.Get(c) != 0.25 || testModString.Get(c) != "off" {
		t.Fatal("handles do not see the new values")
	}
	// A second Config keeps its own values.
	if d := Default(); testModInt.Get(d) != 100 {
		t.Fatal("module values leak between Configs")
	}

	bad := map[[2]string]string{
		{"zz-test-size", "0"}:    "Value for `zz-test-size` must be in the range [1, 1073741824]",
		{"zz-test-size", "x"}:    "Invalid value for `zz-test-size`",
		{"zz-test-size", "010"}:  "Invalid value for `zz-test-size`",
		{"zz-test-size", "+5"}:   "Invalid value for `zz-test-size`",
		{"zz-test-size", "13"}:   "unlucky",
		{"zz-test-rate", "0"}:    "Value for `zz-test-rate` must be in the range (0.000000, 1.000000)",
		{"zz-test-rate", "1"}:    "Value for `zz-test-rate` must be in the range (0.000000, 1.000000)",
		{"zz-test-rate", "nan"}:  "Invalid value for `zz-test-rate`",
		{"zz-test-rate", " 0.1"}: "Invalid value for `zz-test-rate`",
		{"zz-test-mode", "on"}:   "bad mode",
	}
	for in, msg := range bad {
		err := c.Set(in[0], in[1], false)
		want := "CONFIG SET failed (possibly related to argument '" + in[0] + "') - " + msg
		if err == nil || err.Error() != want {
			t.Errorf("Set %s %q: err = %v, want %q", in[0], in[1], err, want)
		}
	}
	if testModInt.Get(c) != 200 {
		t.Fatal("a rejected value was stored")
	}
}

func TestModuleParamDuplicatePanics(t *testing.T) {
	for _, name := range []string{"zz-test-size", "Upper-Case", ""} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("RegisterModuleInt(%q) did not panic", name)
				}
			}()
			RegisterModuleInt(ModuleIntParam{Name: name})
		}()
	}
}

// TestModuleParamCoreNameCollisionPanics checks a module parameter cannot
// take the name of a core parameter, an ignored redis.conf directive or a
// legacy alias, which would silently replace it in the CONFIG table. Every
// registration function is checked, and a rejected name leaves the registry
// unchanged.
func TestModuleParamCoreNameCollisionPanics(t *testing.T) {
	before := len(moduleDefs)
	for _, name := range []string{"maxmemory", "port", "daemonize", "slaveof", "web-port", "rename-command"} {
		for kind, register := range map[string]func(){
			"int":    func() { RegisterModuleInt(ModuleIntParam{Name: name}) },
			"float":  func() { RegisterModuleFloat(ModuleFloatParam{Name: name, Max: 1}) },
			"string": func() { RegisterModuleString(ModuleStringParam{Name: name}) },
		} {
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("RegisterModule %s %q did not panic", kind, name)
					}
				}()
				register()
			}()
		}
	}
	if len(moduleDefs) != before {
		t.Fatalf("rejected names were registered: %d -> %d", before, len(moduleDefs))
	}
	c := Default()
	if got := c.Get("port"); len(got) != 1 || got[0][1] != "6379" {
		t.Fatalf("port = %q after the attempts", got)
	}
}

func TestModuleParamFromConfigFile(t *testing.T) {
	c := Default()
	if err := c.applyDirective(strings.Fields("zz-test-size 300")); err != nil {
		t.Fatal(err)
	}
	if testModInt.Get(c) != 300 {
		t.Fatalf("config file directive not applied: %d", testModInt.Get(c))
	}
}
