// Catalogue entries for the server, connection, cluster, pub/sub and
// scripting-admin commands. They are reference cards: safe read-only examples
// run in place, everything that changes server or connection state is handed
// to the Console, and the subscribe family points at the Pub/Sub page.

package web

// opCard builds an entry whose examples are one command line each.
func opCard(name, family string, kind opKind, summary, syntax string, lines ...string) opEntry {
	e := opEntry{Name: name, Family: family, Summary: summary, Syntax: syntax, Kind: kind}
	for _, l := range lines {
		e.Examples = append(e.Examples, opExample{Steps: []opStep{{Line: l}}})
	}
	return e
}

func init() {
	ref, con, sub := kindReference, kindConsole, kindPubSub
	registerOps(
		// Server.
		opCard("INFO", "server", ref, "Report server statistics and state, optionally one section", "INFO [section [section ...]]", "INFO server", "INFO memory", "INFO keyspace"),
		opCard("TIME", "server", ref, "Return the server clock as seconds and microseconds", "TIME", "TIME"),
		opCard("LASTSAVE", "server", ref, "Return the Unix time of the last successful save", "LASTSAVE", "LASTSAVE"),
		opCard("LOLWUT", "server", ref, "Draw a small piece of generative art with the server version", "LOLWUT [VERSION version]", "LOLWUT"),
		opCard("ROLE", "server", ref, "Report whether the server is a master or a replica and its links", "ROLE", "ROLE"),
		opCard("COMMAND", "server", ref, "Describe the commands the server supports", "COMMAND [COUNT | INFO name [name ...] | DOCS [name ...] | LIST [FILTERBY ...] | GETKEYS command [arg ...]]",
			"COMMAND COUNT", "COMMAND INFO get", "COMMAND GETKEYS SET mykey value", "COMMAND LIST FILTERBY ACLCAT pubsub"),
		opCard("CONFIG", "server", ref, "Read configuration values; SET, REWRITE and RESETSTAT change the server and belong in the Console", "CONFIG GET parameter [parameter ...] | CONFIG SET parameter value | CONFIG REWRITE | CONFIG RESETSTAT",
			"CONFIG GET maxmemory", "CONFIG GET save"),
		opCard("SLOWLOG", "server", ref, "Read the log of slow commands; RESET clears it from the Console", "SLOWLOG GET [count] | SLOWLOG LEN | SLOWLOG RESET", "SLOWLOG GET 5", "SLOWLOG LEN"),
		opCard("LATENCY", "server", ref, "Inspect latency monitor events; RESET clears them from the Console", "LATENCY LATEST | LATENCY HISTORY event | LATENCY DOCTOR | LATENCY RESET [event ...]", "LATENCY LATEST", "LATENCY DOCTOR"),
		opCard("MEMORY", "server", ref, "Report memory use of the server or of one key; PURGE belongs in the Console", "MEMORY STATS | MEMORY USAGE key [SAMPLES count] | MEMORY DOCTOR | MEMORY MALLOC-STATS | MEMORY PURGE", "MEMORY STATS", "MEMORY DOCTOR"),
		opCard("DEBUG", "server", con, "Run server debugging subcommands such as SLEEP, OBJECT and RELOAD", "DEBUG subcommand [arg ...]", "DEBUG OBJECT mykey"),
		opCard("SAVE", "server", con, "Write a snapshot to disk, blocking the server until it finishes", "SAVE", "SAVE"),
		opCard("BGSAVE", "server", con, "Write a snapshot to disk in the background", "BGSAVE [SCHEDULE]", "BGSAVE"),
		opCard("BGREWRITEAOF", "server", con, "Rewrite the append-only file in the background", "BGREWRITEAOF", "BGREWRITEAOF"),
		opCard("SHUTDOWN", "server", con, "Stop the server, optionally saving first", "SHUTDOWN [NOSAVE | SAVE] [NOW] [FORCE] [ABORT]", "SHUTDOWN NOSAVE"),
		opCard("MONITOR", "server", con, "Stream every command the server receives", "MONITOR", "MONITOR"),
		opCard("MODULE", "server", con, "Manage loadable modules", "MODULE LIST | MODULE LOAD path | MODULE UNLOAD name", "MODULE LIST"),
		opCard("ACL", "server", con, "Manage users, permissions and the access log", "ACL LIST | ACL WHOAMI | ACL SETUSER name [rule ...] | ACL DELUSER name ...", "ACL WHOAMI"),
		opCard("REPLICAOF", "server", con, "Make this server a replica of another, or promote it with NO ONE", "REPLICAOF host port | REPLICAOF NO ONE", "REPLICAOF NO ONE"),
		opCard("FAILOVER", "server", con, "Hand the primary role to a caught-up replica, or abort that", "FAILOVER [TO host port [FORCE]] [TIMEOUT ms] | FAILOVER ABORT", "FAILOVER ABORT"),
		opCard("SLAVEOF", "server", con, "Older name of REPLICAOF", "SLAVEOF host port | SLAVEOF NO ONE", "SLAVEOF NO ONE"),
		opCard("SYNC", "server", con, "Internal command a replica uses to request a full copy", "SYNC", "SYNC"),
		opCard("PSYNC", "server", con, "Internal command a replica uses to request a partial or full copy", "PSYNC replicationid offset", "PSYNC ? -1"),
		opCard("REPLCONF", "server", con, "Internal command that configures a replication link", "REPLCONF option value [option value ...]", "REPLCONF listening-port 6380"),
		opCard("WAIT", "server", con, "Block until writes reach a number of replicas", "WAIT numreplicas timeout", "WAIT 1 100"),
		opCard("WAITAOF", "server", con, "Block until writes are synced to the append-only file here and on replicas", "WAITAOF numlocal numreplicas timeout", "WAITAOF 1 0 100"),

		// RESTORE-ASKING is in Redis's server group; the payload is the
		// RESTORE demo's DUMP of "hello" (explore_catalog_keys.go).
		opCard("RESTORE-ASKING", "server", con, "RESTORE as sent during a cluster slot migration; identical to RESTORE here",
			"RESTORE-ASKING key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]",
			"RESTORE-ASKING restored:hello 0 \"\\x00\\x05hello\\x01\\x00\\x24\\xdb\\x0b\\xdd\\xd2\\x5f\\x60\\xce\" REPLACE"),
		opCard("TRIMSLOTS", "server", con, "Delete the keys of hash slots this node no longer owns; fails without cluster support", "TRIMSLOTS RANGES numranges start end [start end ...]", "TRIMSLOTS RANGES 1 0 10"),

		// Cluster.
		opCard("CLUSTER", "cluster", ref, "Inspect cluster state, slots and nodes", "CLUSTER INFO | MYID | SLOTS | SHARDS | NODES | KEYSLOT key | COUNTKEYSINSLOT slot",
			"CLUSTER INFO", "CLUSTER KEYSLOT user:1", "CLUSTER NODES"),

		// Connection.
		opCard("PING", "connection", ref, "Check that the server answers, optionally echoing a message", "PING [message]", "PING", "PING hello"),
		opCard("ECHO", "connection", ref, "Return the given message", "ECHO message", "ECHO hello"),
		opCard("HELLO", "connection", ref, "Show connection details; HELLO with arguments switches protocol and belongs in the Console", "HELLO [protover [AUTH username password] [SETNAME clientname]]", "HELLO"),
		opCard("CLIENT", "connection", ref, "Inspect this connection and the others; KILL, PAUSE, SETNAME and similar belong in the Console", "CLIENT INFO | LIST | GETNAME | ID | SETNAME name | KILL ... | PAUSE ms | UNPAUSE | NO-EVICT on|off | REPLY on|off|skip",
			"CLIENT INFO", "CLIENT LIST", "CLIENT ID"),
		opCard("SELECT", "connection", con, "Switch the connection to another database", "SELECT index", "SELECT 1"),
		opCard("AUTH", "connection", con, "Authenticate the connection", "AUTH [username] password", "AUTH default mypassword"),
		opCard("QUIT", "connection", con, "Close the connection", "QUIT", "QUIT"),
		opCard("RESET", "connection", con, "Reset the connection to its initial state", "RESET", "RESET"),
		opCard("READONLY", "connection", con, "Allow reads from a replica node in cluster mode", "READONLY", "READONLY"),
		opCard("READWRITE", "connection", con, "Undo READONLY on this connection", "READWRITE", "READWRITE"),
		opCard("ASKING", "connection", con, "Flag the connection for a cluster slot migration redirect; fails without cluster support", "ASKING", "ASKING"),

		// Keyspace commands that change server state.
		opCard("MOVE", "keyspace", con, "Move a key to another database", "MOVE key db", "MOVE mykey 1"),
		opCard("SWAPDB", "keyspace", con, "Swap the contents of two databases", "SWAPDB index1 index2", "SWAPDB 0 1"),
		opCard("FLUSHDB", "keyspace", con, "Delete every key of the current database", "FLUSHDB [ASYNC | SYNC]", "FLUSHDB"),
		opCard("FLUSHALL", "keyspace", con, "Delete every key of every database", "FLUSHALL [ASYNC | SYNC]", "FLUSHALL"),
		opCard("MIGRATE", "keyspace", con, "Move keys to another DistCache server, deleting them here unless COPY is given",
			"MIGRATE host port key | \"\" destination-db timeout [COPY] [REPLACE] [AUTH password | AUTH2 username password] [KEYS key [key ...]]",
			"MIGRATE 10.0.0.2 7390 mykey 0 5000", "MIGRATE 10.0.0.2 7390 \"\" 0 5000 COPY KEYS key1 key2"),

		// Pub/Sub.
		opCard("PUBLISH", "pubsub", ref, "Send a message to every client subscribed to a channel", "PUBLISH channel message", "PUBLISH explorer:demo hello"),
		opCard("SPUBLISH", "pubsub", ref, "Send a message to a shard channel", "SPUBLISH shardchannel message", "SPUBLISH explorer:demo hello"),
		opCard("PUBSUB", "pubsub", ref, "List channels and count subscribers", "PUBSUB CHANNELS [pattern] | NUMSUB [channel ...] | NUMPAT | SHARDCHANNELS [pattern] | SHARDNUMSUB [shardchannel ...]",
			"PUBSUB CHANNELS", "PUBSUB NUMSUB news", "PUBSUB NUMPAT"),
		opCard("SUBSCRIBE", "pubsub", sub, "Listen to one or more channels", "SUBSCRIBE channel [channel ...]", "SUBSCRIBE news"),
		opCard("UNSUBSCRIBE", "pubsub", sub, "Stop listening to channels", "UNSUBSCRIBE [channel [channel ...]]", "UNSUBSCRIBE news"),
		opCard("PSUBSCRIBE", "pubsub", sub, "Listen to channels matching glob patterns", "PSUBSCRIBE pattern [pattern ...]", "PSUBSCRIBE news.*"),
		opCard("PUNSUBSCRIBE", "pubsub", sub, "Stop listening to patterns", "PUNSUBSCRIBE [pattern [pattern ...]]", "PUNSUBSCRIBE news.*"),
		opCard("SSUBSCRIBE", "pubsub", sub, "Listen to shard channels", "SSUBSCRIBE shardchannel [shardchannel ...]", "SSUBSCRIBE news"),
		opCard("SUNSUBSCRIBE", "pubsub", sub, "Stop listening to shard channels", "SUNSUBSCRIBE [shardchannel [shardchannel ...]]", "SUNSUBSCRIBE news"),

		// Scripting administration.
		opCard("SCRIPT", "scripting", ref, "Check cached scripts; LOAD, FLUSH and KILL change the script cache and belong in the Console", "SCRIPT EXISTS sha1 [sha1 ...] | LOAD script | FLUSH | KILL",
			"SCRIPT EXISTS ffffffffffffffffffffffffffffffffffffffff"),
		opCard("FUNCTION", "scripting", ref, "List libraries and function engine state; LOAD, DELETE, FLUSH, RESTORE, DUMP and KILL belong in the Console", "FUNCTION LIST | STATS | LOAD code | DELETE library | FLUSH | RESTORE payload | DUMP | KILL",
			"FUNCTION LIST", "FUNCTION STATS"),
	)
}
