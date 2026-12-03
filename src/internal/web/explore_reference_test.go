// Tests for the Explore reference cards: the safe-command list, running a
// reference example in place, console hand-off links, the Pub/Sub card and
// coverage of the server's non-data commands by the catalogue.

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSafeReference(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{"INFO", true}, {"info server", true}, {"TIME", true}, {"PING", true}, {"ECHO hi", true},
		{"DBSIZE", true}, {"ROLE", true}, {"LASTSAVE", true}, {"LOLWUT", true},
		{"COMMAND COUNT", true}, {"COMMAND INFO get", true}, {"COMMAND DOCS get", true},
		{"COMMAND LIST", true}, {"COMMAND GETKEYS SET k v", true},
		{"CONFIG GET maxmemory", true}, {"CLIENT INFO", true}, {"CLIENT LIST", true},
		{"CLIENT GETNAME", true}, {"CLIENT ID", true},
		{"SLOWLOG GET 5", true}, {"SLOWLOG LEN", true},
		{"LATENCY LATEST", true}, {"LATENCY HISTORY command", true}, {"LATENCY DOCTOR", true},
		{"MEMORY STATS", true}, {"MEMORY USAGE k", true}, {"MEMORY DOCTOR", true}, {"MEMORY MALLOC-STATS", true},
		{"PUBSUB CHANNELS", true}, {"PUBSUB NUMSUB a", true}, {"PUBSUB NUMPAT", true},
		{"PUBSUB SHARDCHANNELS", true}, {"PUBSUB SHARDNUMSUB a", true},
		{"SCRIPT EXISTS abc", true}, {"FUNCTION LIST", true}, {"FUNCTION STATS", true},
		{"CLUSTER INFO", true}, {"CLUSTER MYID", true}, {"CLUSTER SLOTS", true}, {"CLUSTER SHARDS", true},
		{"CLUSTER NODES", true}, {"CLUSTER KEYSLOT foo", true}, {"CLUSTER COUNTKEYSINSLOT 1", true},
		{"HELLO", true},

		{"CONFIG SET maxmemory 0", false}, {"CONFIG REWRITE", false}, {"CONFIG RESETSTAT", false},
		{"CLIENT KILL ID 1", false}, {"CLIENT PAUSE 10", false}, {"CLIENT SETNAME x", false},
		{"FUNCTION LOAD code", false}, {"FUNCTION FLUSH", false}, {"FUNCTION DELETE x", false},
		{"DEBUG SLEEP 0", false}, {"FLUSHALL", false}, {"SHUTDOWN", false}, {"SELECT 1", false},
		{"HELLO 3", false}, {"SCRIPT FLUSH", false}, {"SCRIPT LOAD x", false},
		{"LATENCY RESET", false}, {"SLOWLOG RESET", false}, {"MEMORY PURGE", false},
		{"CLUSTER RESET", false}, {"PUBLISH a b", false}, {"SET k v", false},
		{"CONFIG", false}, {"CLIENT", false}, {"", false},
	}
	for _, tt := range tests {
		args, err := parseCommandLine(tt.line)
		if err != nil {
			t.Fatalf("%q: %v", tt.line, err)
		}
		if got := safeReference(args); got != tt.want {
			t.Errorf("safeReference(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

// refOps registers a small reference catalogue.
func refOps(t *testing.T) {
	t.Helper()
	resetOps(t)
	registerOps(
		opEntry{Name: "INFO", Family: "server", Summary: "Server information", Syntax: "INFO [section]", Kind: kindReference,
			Examples: []opExample{{Title: "Server section", Steps: []opStep{{Line: "INFO server"}}}}},
		opEntry{Name: "PUBLISH", Family: "pubsub", Summary: "Send a message", Syntax: "PUBLISH channel message", Kind: kindReference,
			Examples: []opExample{{Steps: []opStep{{Line: "PUBLISH news hello"}}}}},
		opEntry{Name: "FLUSHALL", Family: "keyspace", Summary: "Delete everything", Syntax: "FLUSHALL [ASYNC|SYNC]", Kind: kindConsole,
			Examples: []opExample{{Steps: []opStep{{Line: `FLUSHALL ASYNC "a&b"`}}}}},
		opEntry{Name: "SUBSCRIBE", Family: "pubsub", Summary: "Listen to channels", Syntax: "SUBSCRIBE channel [channel ...]", Kind: kindPubSub,
			Examples: []opExample{{Steps: []opStep{{Line: "SUBSCRIBE news"}}}}},
	)
}

func TestExplore_ReferenceRun(t *testing.T) {
	e := newConsoleEnv(t)
	refOps(t)

	panel := e.getRec("/explore/op?name=INFO&ex=0", map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(panel, `hx-post="/explore/ref"`) || !strings.Contains(panel, "INFO server") {
		t.Errorf("reference card has no Run: %s", panel)
	}
	rec := e.post(t, "/explore/ref", url.Values{"name": {"INFO"}, "ex": {"0"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "redis_version") {
		t.Errorf("INFO run: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.post(t, "/explore/ref", url.Values{"name": {"PUBLISH"}, "ex": {"0"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "reply-int") {
		t.Errorf("PUBLISH run: %d %s", rec.Code, rec.Body.String())
	}

	card := e.getRec("/explore/op?name=FLUSHALL&ex=0", map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(card, `href="/console?line=FLUSHALL%20ASYNC%20%22a%26b%22"`) {
		t.Errorf("console card has no escaped Open in Console link: %s", card)
	}
	if strings.Contains(card, "/explore/ref") || strings.Contains(card, ">Run<") {
		t.Errorf("console card has a Run button: %s", card)
	}
	rec = e.post(t, "/explore/ref", url.Values{"name": {"FLUSHALL"}, "ex": {"0"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Run this from the Console") {
		t.Errorf("console run: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.post(t, "/explore/ref", url.Values{"name": {"SUBSCRIBE"}, "ex": {"0"}})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("pubsub run: %d", rec.Code)
	}
}

func TestExplore_PubSubCard(t *testing.T) {
	e := newConsoleEnv(t)
	refOps(t)
	card := e.getRec("/explore/op?name=SUBSCRIBE&ex=0", map[string]string{"HX-Request": "true"}).Body.String()
	if !strings.Contains(card, `href="/pubsub"`) {
		t.Errorf("no Pub/Sub link: %s", card)
	}
	if strings.Contains(card, "/explore/ref") {
		t.Errorf("pubsub card has a Run: %s", card)
	}
}

func TestExplore_RefErrorSwap(t *testing.T) {
	e := newConsoleEnv(t)
	body := e.getRec("/explore", nil).Body.String()
	if !strings.Contains(body, `src="/static/explore.js"`) {
		t.Errorf("explore page does not load explore.js")
	}
}

func TestCatalog_NonDataCoverage(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	var names []string
	for _, g := range []string{"server", "connection", "cluster", "pubsub"} {
		v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "ACLCAT", g)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range v.Elems {
			names = append(names, string(n.Str))
		}
	}
	if len(names) < 40 {
		t.Fatalf("only %d commands listed", len(names))
	}
	for _, n := range names {
		op, ok := lookupOp(n)
		if !ok {
			t.Errorf("%s has no catalogue entry", n)
			continue
		}
		if strings.TrimSpace(op.Summary) == "" {
			t.Errorf("%s has no summary", n)
		}
		if !strings.HasPrefix(strings.ToUpper(op.Syntax), strings.ToUpper(n)) {
			t.Errorf("%s syntax %q does not start with the command name", n, op.Syntax)
		}
		if len(op.Examples) == 0 || len(op.Examples[0].Steps) == 0 {
			t.Errorf("%s has no example", n)
		}
		switch op.Kind {
		case kindReference, kindConsole, kindPubSub:
		default:
			t.Errorf("%s has kind %q", n, op.Kind)
		}
		for _, ex := range op.Examples {
			for _, st := range ex.Steps {
				args, err := parseCommandLine(st.Line)
				if err != nil || len(args) == 0 || !strings.EqualFold(args[0], n) {
					t.Errorf("%s example %q does not start with the command", n, st.Line)
				}
				if op.Kind == kindReference && !refRunnable(args) {
					t.Errorf("%s reference example %q is not runnable", n, st.Line)
				}
			}
		}
	}
	for _, n := range []string{"SCRIPT", "FUNCTION", "MOVE", "SELECT", "FLUSHALL", "FLUSHDB", "SWAPDB"} {
		if _, ok := lookupOp(n); !ok {
			t.Errorf("%s has no catalogue entry", n)
		}
	}
}
