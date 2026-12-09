package config

import (
	"strings"
	"testing"
)

// Immutable module parameters registered for these tests, one per kind.
var (
	testImmInt = RegisterModuleInt(ModuleIntParam{Name: "zz-test-imm-int", Default: 4, Min: 1, Max: 64, Immutable: true})
	testImmFlt = RegisterModuleFloat(ModuleFloatParam{Name: "zz-test-imm-flt", Default: 0.5, Min: 0, Max: 1, Immutable: true})
	testImmStr = RegisterModuleString(ModuleStringParam{Name: "zz-test-imm-str", Default: "a", Immutable: true})
)

// TestModuleParamImmutable checks CONFIG SET refuses an immutable module
// parameter with Redis's error while load time (config file, command line)
// still sets it and CONFIG GET reads it.
func TestModuleParamImmutable(t *testing.T) {
	c := Default()
	for _, name := range []string{"zz-test-imm-int", "zz-test-imm-flt", "zz-test-imm-str"} {
		if c.Mutable(name) {
			t.Errorf("%s reported mutable", name)
		}
		v := map[string]string{"zz-test-imm-int": "8", "zz-test-imm-flt": "0.25", "zz-test-imm-str": "b"}[name]
		err := c.Set(name, v, false)
		want := "CONFIG SET failed (possibly related to argument '" + name + "') - can't set immutable config"
		if err == nil || err.Error() != want {
			t.Errorf("CONFIG SET %s = %v, want %q", name, err, want)
		}
	}
	if testImmInt.Get(c) != 4 || testImmFlt.Get(c) != 0.5 || testImmStr.Get(c) != "a" {
		t.Fatal("a refused CONFIG SET changed the value")
	}
	if err := c.applyDirective(strings.Fields("zz-test-imm-int 8")); err != nil {
		t.Fatal(err)
	}
	if err := c.ParseArgs([]string{"--zz-test-imm-flt", "0.25", "--zz-test-imm-str", "b"}); err != nil {
		t.Fatal(err)
	}
	if testImmInt.Get(c) != 8 || testImmFlt.Get(c) != 0.25 || testImmStr.Get(c) != "b" {
		t.Fatalf("load-time values: %d %g %q", testImmInt.Get(c), testImmFlt.Get(c), testImmStr.Get(c))
	}
	if g := c.Get("zz-test-imm-int"); len(g) != 1 || g[0][1] != "8" {
		t.Fatalf("CONFIG GET = %v", g)
	}
	// Load time still validates.
	if err := c.applyDirective(strings.Fields("zz-test-imm-int 1000")); err == nil {
		t.Fatal("out-of-range load-time value accepted")
	}
	if !c.Mutable("zz-test-rate") {
		t.Fatal("a parameter not marked Immutable must stay settable")
	}
}
