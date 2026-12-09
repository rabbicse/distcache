// Catalogue entries for the generic key commands of the keyspace group:
// deleting, expiring, renaming, copying, scanning and sorting keys. MOVE,
// SWAPDB, FLUSHDB and FLUSHALL live in explore_catalog_server.go because they
// change server state and are handed to the Console.

package web

func init() {
	const ks = "keyspace"
	registerOps(
		demoEntry("DEL", ks, "Delete keys and return how many existed", "DEL key [key ...]",
			demoExample("Delete one of two keys", true, strs("$a", "$b"), strs("MSET $a 1 $b 2"), "DEL $a")),
		demoEntry("UNLINK", ks, "Delete keys, freeing large values in the background", "UNLINK key [key ...]",
			demoExample("Unlink a key", true, strs("$k"), strs("SET $k 1"), "UNLINK $k")),
		demoEntry("EXISTS", ks, "Count how many of the given keys exist", "EXISTS key [key ...]",
			demoExample("One exists, one does not", false, strs("$a", "$b"), strs("SET $a 1"), "EXISTS $a $b")),
		demoEntry("TOUCH", ks, "Mark keys as just used and return how many exist", "TOUCH key [key ...]",
			demoExample("Touch a key", false, strs("$k"), strs("SET $k 1"), "TOUCH $k")),
		demoEntry("TYPE", ks, "Return the data type stored at a key", "TYPE key",
			demoExample("A string", false, strs("$k"), strs("SET $k 1"), "TYPE $k"),
			demoExample("A list", false, strs("$l"), strs("RPUSH $l a b"), "TYPE $l")),
		demoEntry("EXPIRE", ks, "Give a key a time to live in seconds, optionally under a condition", "EXPIRE key seconds [NX | XX | GT | LT]",
			demoExample("Expire in a minute", true, strs("$k"), strs("SET $k v"), "EXPIRE $k 60"),
			demoExample("NX only sets a missing expiry", false, strs("$k"), strs("SET $k v EX 300"), "EXPIRE $k 60 NX"),
			demoExample("GT only extends an expiry", true, strs("$k"), strs("SET $k v EX 100"), "EXPIRE $k 600 GT")),
		demoEntry("PEXPIRE", ks, "Give a key a time to live in milliseconds", "PEXPIRE key milliseconds [NX | XX | GT | LT]",
			demoExample("Expire in a minute", true, strs("$k"), strs("SET $k v"), "PEXPIRE $k 60000")),
		demoEntry("EXPIREAT", ks, "Expire a key at a Unix time in seconds", "EXPIREAT key unix-time-seconds [NX | XX | GT | LT]",
			demoExample("Expire in the year 2100", true, strs("$k"), strs("SET $k v"), "EXPIREAT $k 4102444800")),
		demoEntry("PEXPIREAT", ks, "Expire a key at a Unix time in milliseconds", "PEXPIREAT key unix-time-milliseconds [NX | XX | GT | LT]",
			demoExample("Expire in the year 2100", true, strs("$k"), strs("SET $k v"), "PEXPIREAT $k 4102444800000")),
		demoEntry("TTL", ks, "Return the remaining time to live in seconds (-1 none, -2 missing)", "TTL key",
			demoExample("Key with an expiry", false, strs("$k"), strs("SET $k v EX 120"), "TTL $k"),
			demoExample("Key without an expiry", false, strs("$k"), strs("SET $k v"), "TTL $k")),
		demoEntry("PTTL", ks, "Return the remaining time to live in milliseconds", "PTTL key",
			demoExample("Key with an expiry", false, strs("$k"), strs("SET $k v EX 120"), "PTTL $k")),
		demoEntry("EXPIRETIME", ks, "Return the absolute Unix time a key expires, in seconds", "EXPIRETIME key",
			demoExample("Key that expires in 2100", false, strs("$k"), strs("SET $k v EXAT 4102444800"), "EXPIRETIME $k")),
		demoEntry("PEXPIRETIME", ks, "Return the absolute Unix time a key expires, in milliseconds", "PEXPIRETIME key",
			demoExample("Key that expires in 2100", false, strs("$k"), strs("SET $k v PXAT 4102444800000"), "PEXPIRETIME $k")),
		demoEntry("PERSIST", ks, "Remove the expiry from a key", "PERSIST key",
			demoExample("Make a key permanent", true, strs("$k"), strs("SET $k v EX 120"), "PERSIST $k")),
		demoEntry("KEYS", ks, "List keys matching a glob pattern; scans everything, so avoid it on large data", "KEYS pattern",
			demoExample("Explorer keys only", false, strs("$a"), strs("MSET $a 1 $b 2"), "KEYS $*")),
		demoEntry("SCAN", ks, "Walk the keyspace in small steps with a cursor", "SCAN cursor [MATCH pattern] [COUNT count] [TYPE type]",
			demoExample("Scan explorer keys", false, strs("$a"), strs("MSET $a 1 $b 2"), "SCAN 0 MATCH $* COUNT 100")),
		demoEntry("RANDOMKEY", ks, "Return a random key of the database", "RANDOMKEY",
			demoExample("Pick any key", false, strs("$a"), strs("SET $a 1"), "RANDOMKEY")),
		demoEntry("DBSIZE", ks, "Return the number of keys in the current database", "DBSIZE",
			demoExample("Count keys", false, strs("$a"), strs("SET $a 1"), "DBSIZE")),
		demoEntry("RENAME", ks, "Rename a key, replacing any key at the new name", "RENAME key newkey",
			demoExample("Rename a key", true, strs("$old", "$new"), strs("SET $old v"), "RENAME $old $new")),
		demoEntry("RENAMENX", ks, "Rename a key only when the new name is free", "RENAMENX key newkey",
			demoExample("The new name is free", true, strs("$old", "$new"), strs("SET $old v"), "RENAMENX $old $new"),
			demoExample("The new name is taken", false, strs("$old", "$new"), strs("SET $old v", "SET $new w"), "RENAMENX $old $new")),
		demoEntry("COPY", ks, "Copy a value to a new key", "COPY source destination [DB destination-db] [REPLACE]",
			demoExample("Copy a list", true, strs("$src", "$dst"), strs("RPUSH $src a b c"), "COPY $src $dst"),
			demoExample("REPLACE overwrites the destination", true, strs("$src", "$dst"), strs("SET $src new", "SET $dst old"), "COPY $src $dst REPLACE")),
		demoEntry("OBJECT", ks, "Inspect how a key is stored: encoding, idle time, reference count or access frequency", "OBJECT ENCODING key | FREQ key | IDLETIME key | REFCOUNT key | HELP",
			demoExample("A number is stored as an int", false, strs("$k"), strs("SET $k 12345"), "OBJECT ENCODING $k"),
			demoExample("A small list is compact", false, strs("$l"), strs("RPUSH $l a b"), "OBJECT ENCODING $l"),
			demoExample("Idle time of a fresh key", false, strs("$k"), strs("SET $k v"), "OBJECT IDLETIME $k")),
		demoEntry("DUMP", ks, "Serialize the value of a key", "DUMP key",
			demoExample("Dump a string", false, strs("$k"), strs("SET $k hello"), "DUMP $k")),
		// The payload is a DCSNAP DUMP of the string "hello" (see
		// storage/codec.go): type 0x00, length 0x05, "hello", version 0x01,
		// then a CRC64 (ECMA) of everything before it, little endian. Change
		// one byte and RESTORE answers "payload version or checksum are wrong";
		// TestDemos_StringsKeys fails if the format changes and this goes stale.
		demoEntry("RESTORE", ks, "Create a key from a serialized value made by DUMP", "RESTORE key ttl serialized-value [REPLACE] [ABSTTL] [IDLETIME seconds] [FREQ frequency]",
			demoExample("Restore a dumped string", true, strs("$k"), nil, "RESTORE $k 0 \"\\x00\\x05hello\\x01\\x00\\x24\\xdb\\x0b\\xdd\\xd2\\x5f\\x60\\xce\"")),
		demoEntry("SORT", ks, "Sort a list, set or sorted set, optionally by external keys, with paging and storing", "SORT key [BY pattern] [LIMIT offset count] [GET pattern ...] [ASC | DESC] [ALPHA] [STORE destination]",
			demoExample("Sort numbers", false, strs("$nums"), strs("RPUSH $nums 3 1 2"), "SORT $nums"),
			demoExample("BY orders by another key's value, LIMIT pages", false, strs("$items"), strs("RPUSH $items a b c", "MSET $a 3 $b 1 $c 2"), "SORT $items BY $* LIMIT 0 2"),
			demoExample("STORE saves the result in a key", true, strs("$items", "$sorted"), strs("RPUSH $items c a b"), "SORT $items ALPHA STORE $sorted")),
		demoEntry("SORT_RO", ks, "Read-only SORT that cannot store its result", "SORT_RO key [BY pattern] [LIMIT offset count] [GET pattern ...] [ASC | DESC] [ALPHA]",
			demoExample("Sort words", false, strs("$words"), strs("RPUSH $words pear apple fig"), "SORT_RO $words ALPHA DESC")),
	)
}
