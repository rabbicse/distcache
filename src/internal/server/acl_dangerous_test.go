// Test that the @dangerous ACL category holds exactly the commands Redis 8.4
// puts in it (explicit @dangerous or the admin flag, per commands.def), for
// the commands this server implements.
package server_test

import (
	"slices"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// redisDangerous lists the commands and subcommands in Redis 8.4's
// @dangerous category, extracted from src/commands.def. SENTINEL is left out
// because this server does not have it.
var redisDangerous = []string{
	"acl|deluser", "acl|dryrun", "acl|getuser", "acl|list", "acl|load", "acl|log", "acl|save", "acl|setuser", "acl|users",
	"bgrewriteaof", "bgsave",
	"client|kill", "client|list", "client|no-evict", "client|pause", "client|unblock", "client|unpause",
	"cluster|addslots", "cluster|addslotsrange", "cluster|bumpepoch", "cluster|count-failure-reports",
	"cluster|delslots", "cluster|delslotsrange", "cluster|failover", "cluster|flushslots", "cluster|forget",
	"cluster|meet", "cluster|migration", "cluster|replicas", "cluster|replicate", "cluster|reset",
	"cluster|saveconfig", "cluster|set-config-epoch", "cluster|setslot", "cluster|slaves", "cluster|syncslots",
	"config|get", "config|resetstat", "config|rewrite", "config|set",
	"debug", "failover", "flushall", "flushdb", "info", "keys", "lastsave",
	"latency|doctor", "latency|graph", "latency|histogram", "latency|history", "latency|latest", "latency|reset",
	"migrate", "module|list", "module|load", "module|loadex", "module|unload", "monitor",
	"pfdebug", "pfselftest", "psync", "replconf", "replicaof", "restore", "restore-asking", "role", "save",
	"shutdown", "slaveof", "slowlog|get", "slowlog|len", "slowlog|reset", "sort", "sort_ro", "swapdb", "sync",
	"trimslots",
}

// TestACLDangerousCategory checks ACL CAT dangerous equals redisDangerous.
func TestACLDangerousCategory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	v, err := c.Do("ACL", "CAT", "dangerous")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range v.Elems {
		got = append(got, string(e.Str))
	}
	for _, n := range redisDangerous {
		if !slices.Contains(got, n) {
			t.Errorf("%s is @dangerous in Redis 8.4 but not here", n)
		}
	}
	for _, n := range got {
		if !slices.Contains(redisDangerous, n) {
			t.Errorf("%s is @dangerous here but not in Redis 8.4", n)
		}
	}
}
