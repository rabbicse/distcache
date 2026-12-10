package config

import (
	"strings"
	"testing"
)

// Boolean and enum module parameters registered for these tests.
var (
	testBool    = RegisterModuleBool(ModuleBoolParam{Name: "zz-test-bool", Default: true})
	testImmBool = RegisterModuleBool(ModuleBoolParam{Name: "zz-test-imm-bool", Immutable: true})
	testEnum    = RegisterModuleEnum(ModuleEnumParam{Name: "zz-test-enum", Default: "block", Values: []string{"block", "first", "last"}})
	testImmEnum = RegisterModuleEnum(ModuleEnumParam{Name: "zz-test-imm-enum", Default: "a", Values: []string{"a", "b"}, Immutable: true})
)

// getOne returns the CONFIG GET value of name.
func getOne(t *testing.T, c *Config, name string) string {
	t.Helper()
	g := c.Get(name)
	if len(g) != 1 {
		t.Fatalf("CONFIG GET %s = %v", name, g)
	}
	return g[0][1]
}

func TestModuleParamBool(t *testing.T) {
	c := Default()
	if !testBool.Get(c) || getOne(t, c, "zz-test-bool") != "yes" {
		t.Fatal("default not applied")
	}
	if err := c.Set("zz-test-bool", "NO", false); err != nil {
		t.Fatal(err)
	}
	if testBool.Get(c) || getOne(t, c, "zz-test-bool") != "no" {
		t.Fatalf("after NO: %v %q", testBool.Get(c), getOne(t, c, "zz-test-bool"))
	}
	err := c.Set("zz-test-bool", "1", false)
	want := "CONFIG SET failed (possibly related to argument 'zz-test-bool') - argument must be 'yes' or 'no'"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestModuleParamEnum(t *testing.T) {
	c := Default()
	if testEnum.Get(c) != "block" || getOne(t, c, "zz-test-enum") != "block" {
		t.Fatal("default not applied")
	}
	// Matching ignores case; the canonical name is stored.
	if err := c.Set("zz-test-enum", "LaSt", false); err != nil {
		t.Fatal(err)
	}
	if testEnum.Get(c) != "last" || getOne(t, c, "zz-test-enum") != "last" {
		t.Fatalf("after LaSt: %q %q", testEnum.Get(c), getOne(t, c, "zz-test-enum"))
	}
	err := c.Set("zz-test-enum", "newest", false)
	want := "CONFIG SET failed (possibly related to argument 'zz-test-enum') - argument(s) must be one of the following: block, first, last"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if testEnum.Get(c) != "last" {
		t.Fatal("a refused value was stored")
	}
}

func TestModuleParamBoolEnumLoadTime(t *testing.T) {
	c := Default()
	for _, name := range []string{"zz-test-imm-bool", "zz-test-imm-enum"} {
		if c.Mutable(name) {
			t.Errorf("%s reported mutable", name)
		}
	}
	if err := c.applyDirective(strings.Fields("zz-test-imm-bool yes")); err != nil {
		t.Fatal(err)
	}
	if err := c.ParseArgs([]string{"--zz-test-imm-enum", "b"}); err != nil {
		t.Fatal(err)
	}
	if !testImmBool.Get(c) || testImmEnum.Get(c) != "b" {
		t.Fatalf("load-time values: %v %q", testImmBool.Get(c), testImmEnum.Get(c))
	}
	if err := c.applyDirective(strings.Fields("zz-test-imm-enum c")); err == nil {
		t.Fatal("unknown load-time enum value accepted")
	}
}

func TestModuleEnumRegistrationChecksDefault(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a default outside Values did not panic")
		}
	}()
	RegisterModuleEnum(ModuleEnumParam{Name: "zz-test-bad-enum", Default: "x", Values: []string{"a"}})
}
