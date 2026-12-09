package server

import "testing"

// TestValidateModuleArgs checks the registration rules for argument tables:
// the shapes Redis's moduleValidateCommandArgs refuses panic at startup, and
// the constructors' shapes are accepted.
func TestValidateModuleArgs(t *testing.T) {
	ok := []moduleArg{
		argKey("key"), argString("s").multi(), argInt("i").opt().tok("I"), argDouble("d"), argPattern("p"), argTime("t"),
		argToken("flag", "FLAG").opt(),
		argOneOf("mode", argToken("a", "A"), argToken("b", "B")),
		argBlock("limit", argInt("offset"), argInt("count")).tok("LIMIT").opt().multiToken(),
	}
	validateModuleArgs("x.ok", ok)
	for name, bad := range map[string][]moduleArg{
		"no name":              {{Type: argTypeString}},
		"unknown type":         {{Name: "a", Type: "bulk"}},
		"token without token":  {{Name: "a", Type: argTypeToken}},
		"oneof without args":   {argOneOf("a")},
		"string with subargs":  {{Name: "a", Type: argTypeString, Args: []moduleArg{argInt("b")}}},
		"key spec on a string": {{Name: "a", Type: argTypeString, KeySpec: 1}},
		"bad nested":           {argBlock("a", moduleArg{Type: argTypeInteger})},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			validateModuleArgs("x.bad", bad)
		}()
	}
}
