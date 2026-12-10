// Operation catalogue model for the Explore page: the entry, example and step
// types, the family list, and the registry the catalogue files fill from
// their init functions.

package web

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// opKind says how the explorer treats an entry.
type opKind string

const (
	// kindDemo entries run on a per-session key namespace with snapshots.
	kindDemo opKind = "demo"
	// kindReference entries are documented but never run.
	kindReference opKind = "reference"
	// kindConsole entries are handed to the Console.
	kindConsole opKind = "console"
	// kindPubSub entries run through the Pub/Sub demo.
	kindPubSub opKind = "pubsub"
)

// opStep is one command of an example.
type opStep struct {
	// Line is the command in console syntax (parsed by parseCommandLine).
	Line string
	// Other runs the line on a second, temporary client.
	Other bool
}

// opExample is one runnable scenario for an entry.
type opExample struct {
	Title string
	// Setup lines and Watch names use $name placeholders.
	Setup []string
	// Library is Lua function library code the example needs. The runner
	// loads it before the setup unless a library of the same name with the
	// same code is already loaded, and refuses the run when a library of that
	// name has other code. It is never replaced and never removed.
	Library string
	Steps   []opStep
	Watch   []string
	// View is "", "bits" or "geo".
	View string
	// Changes is true when the run is meant to change a watched key.
	Changes bool
}

// opEntry describes one command in the catalogue.
type opEntry struct {
	// Name is the upper-case command name.
	Name string
	// Family is one of the opFamilies keys.
	Family   string
	Summary  string
	Syntax   string
	Kind     opKind
	Examples []opExample
}

// opFamily is a catalogue family; Key equals the server command group name,
// or for a module command its module ACL category (such as "bloom"). Vector
// set commands have no ACL category in Redis, so their family is keyed by
// the module name, "vectorset".
type opFamily struct{ Key, Title string }

// opFamilies lists the families in display order.
var opFamilies = []opFamily{
	{"string", "Strings"},
	{"bitmap", "Bitmaps"},
	{"hash", "Hashes"},
	{"list", "Lists"},
	{"set", "Sets"},
	{"sortedset", "Sorted sets"},
	{"stream", "Streams"},
	{"geo", "Geo"},
	{"hyperloglog", "HyperLogLog"},
	// Module data types, keyed by their module ACL category (vector sets,
	// which have none, by their module name). Families
	// without entries are hidden, so a type's family is listed here before
	// its catalogue file exists.
	{"bloom", "Bloom filters"},
	{"cuckoo", "Cuckoo filters"},
	{"cms", "Count-min sketches"},
	{"topk", "Top-K"},
	{"tdigest", "t-digest"},
	{"json", "JSON"},
	{"timeseries", "Time series"},
	{"vectorset", "Vector sets"},
	{"search", "Search"},
	{"keyspace", "Keys"},
	{"transaction", "Transactions"},
	{"scripting", "Scripting"},
	{"pubsub", "Pub/Sub"},
	{"connection", "Connection"},
	{"server", "Server"},
	{"cluster", "Cluster"},
}

// opRegistry holds the registered entries by upper-case name.
var (
	opMu       sync.RWMutex
	opRegistry = map[string]*opEntry{}
)

// registerOps adds entries to the catalogue. It panics on a duplicate name or
// an unknown family, since both are programming errors in a catalogue file.
func registerOps(entries ...opEntry) {
	opMu.Lock()
	defer opMu.Unlock()
	for _, e := range entries {
		e.Name = strings.ToUpper(e.Name)
		if _, dup := opRegistry[e.Name]; dup {
			panic(fmt.Sprintf("explore: duplicate operation %s", e.Name))
		}
		known := false
		for _, f := range opFamilies {
			if f.Key == e.Family {
				known = true
				break
			}
		}
		if !known {
			panic(fmt.Sprintf("explore: operation %s has unknown family %q", e.Name, e.Family))
		}
		e := e
		opRegistry[e.Name] = &e
	}
}

// lookupOp finds an entry by name, ignoring case.
func lookupOp(name string) (*opEntry, bool) {
	opMu.RLock()
	defer opMu.RUnlock()
	e, ok := opRegistry[strings.ToUpper(name)]
	return e, ok
}

// opsByFamily groups the entries by family key, each slice sorted by name.
func opsByFamily() map[string][]*opEntry {
	opMu.RLock()
	defer opMu.RUnlock()
	out := map[string][]*opEntry{}
	for _, e := range opRegistry {
		out[e.Family] = append(out[e.Family], e)
	}
	for _, l := range out {
		sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	}
	return out
}
