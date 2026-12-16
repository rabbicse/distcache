// Tests for the client-side filter evaluator and the element attributes.

package main

import (
	"encoding/json"
	"testing"
)

func TestFilterEval(t *testing.T) {
	a := map[string]float64{"cat": 3, "year": 2010}
	cases := map[string]bool{
		".cat == 3":                         true,
		".cat != 3":                         false,
		".cat == 3 and .year >= 2010":       true,
		".cat == 3 && .year > 2010":         false,
		".cat == 4 or .year < 2011":         true,
		".cat == 4 || .year <= 2009":        false,
		"not .cat == 4":                     true,
		"!(.cat == 3)":                      false,
		"(.year - 2000) * 2 == 20":          true,
		".year % 10 == 0 and .cat / 3 == 1": true,
		"-.cat < 0":                         true,
		".cat > 1.5":                        true,
		".cat == .5 + 2.5":                  true,
		".missing == 1":                     false,
		".missing == 1 or .cat == 3":        false, // a missing field excludes the element
		"true":                              true,
		"false or .cat == 3 and .year == 1": false,
		".cat == 3 or .year == 1 and false": true, // and binds tighter than or
		".cat":                              true,
	}
	for expr, want := range cases {
		e, err := parseFilter(expr)
		if err != nil {
			t.Errorf("%q: %v", expr, err)
			continue
		}
		if got := matches(e, a); got != want {
			t.Errorf("%q = %v, want %v", expr, got, want)
		}
	}
}

func TestFilterRejects(t *testing.T) {
	for _, expr := range []string{
		"",
		".cat ==",
		"(.cat == 3",
		".cat == 3)",
		`.name == "x"`,
		".tags in [1, 2]",
		"foo == 1",
	} {
		if _, err := parseFilter(expr); err == nil {
			t.Errorf("%q parsed", expr)
		}
	}
}

func TestFilterFields(t *testing.T) {
	e, err := parseFilter(".cat == 1 or not (.year + .other > 3)")
	if err != nil {
		t.Fatal(err)
	}
	got := filterFields(e)
	if len(got) != 3 || got[0] != "cat" || got[1] != "year" || got[2] != "other" {
		t.Fatalf("got %v", got)
	}
}

func TestAttrsJSON(t *testing.T) {
	for _, i := range []int{0, 7, 123, 99999} {
		var got map[string]float64
		if err := json.Unmarshal([]byte(attrsJSON(i)), &got); err != nil {
			t.Fatal(err)
		}
		want := attrs(i)
		if got["cat"] != want["cat"] || got["year"] != want["year"] || len(got) != 2 {
			t.Fatalf("id %d: JSON %v, attrs %v", i, got, want)
		}
	}
}
