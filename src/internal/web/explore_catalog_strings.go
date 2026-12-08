// Catalogue entries for the string, bitmap and HyperLogLog commands. Every
// entry is a demo: setup lines build small sample keys, the steps run the
// command, and the watched keys are shown before and after.

package web

// strs is shorthand for a list of command lines or key names.
func strs(s ...string) []string { return s }

// demoExample builds an example whose steps are plain command lines on the
// main client.
func demoExample(title string, changes bool, watch, setup []string, steps ...string) opExample {
	ex := opExample{Title: title, Setup: setup, Watch: watch, Changes: changes}
	for _, l := range steps {
		ex.Steps = append(ex.Steps, opStep{Line: l})
	}
	return ex
}

// demoEntry builds a demo entry.
func demoEntry(name, family, summary, syntax string, examples ...opExample) opEntry {
	return opEntry{Name: name, Family: family, Summary: summary, Syntax: syntax, Kind: kindDemo, Examples: examples}
}

// bitsView returns ex with the bit-grid view selected.
func bitsView(ex opExample) opExample {
	ex.View = "bits"
	return ex
}

func init() {
	const str, bit, hll = "string", "bitmap", "hyperloglog"
	registerOps(
		// Strings.
		demoEntry("GET", str, "Return the value of a key, or nil when it does not exist", "GET key",
			demoExample("Read a value", false, strs("$greeting"), strs("SET $greeting hello"), "GET $greeting"),
			demoExample("A missing key replies nil", false, strs("$nothing"), nil, "GET $nothing")),
		demoEntry("SET", str, "Store a string value, optionally only if the key is new or exists, with an expiry", "SET key value [NX | XX | IFEQ value | IFNE value | IFDEQ digest | IFDNE digest] [GET] [EX seconds | PX ms | EXAT ts | PXAT ts | KEEPTTL]",
			demoExample("NX leaves an existing key alone", false, strs("$lock"), strs("SET $lock held"), "SET $lock other NX"),
			demoExample("IFEQ replaces a value only when it matches", true, strs("$v"), strs("SET $v old"), "SET $v new IFEQ old"),
			demoExample("GET returns the old value while replacing it", true, strs("$v"), strs("SET $v old"), "SET $v new GET")),
		demoEntry("SETNX", str, "Set a key only when it does not exist", "SETNX key value",
			demoExample("Create a key that is new", true, strs("$k"), nil, "SETNX $k first"),
			demoExample("An existing key is left alone", false, strs("$k"), strs("SET $k first"), "SETNX $k second")),
		demoEntry("SETEX", str, "Store a value together with an expiry in seconds", "SETEX key seconds value",
			demoExample("Store a value for a minute", true, strs("$k"), nil, "SETEX $k 60 hello")),
		demoEntry("PSETEX", str, "Store a value together with an expiry in milliseconds", "PSETEX key milliseconds value",
			demoExample("Store a value for a minute", true, strs("$k"), nil, "PSETEX $k 60000 hello")),
		demoEntry("GETSET", str, "Replace a value and return the old one (older form of SET ... GET)", "GETSET key value",
			demoExample("Swap in a new value", true, strs("$k"), strs("SET $k old"), "GETSET $k new")),
		demoEntry("GETDEL", str, "Return a value and delete the key", "GETDEL key",
			demoExample("Read and remove", true, strs("$k"), strs("SET $k once"), "GETDEL $k")),
		demoEntry("GETEX", str, "Return a value and change its expiry", "GETEX key [EX seconds | PX ms | EXAT ts | PXAT ts | PERSIST]",
			demoExample("Read and set an expiry", true, strs("$k"), strs("SET $k hello"), "GETEX $k EX 60"),
			demoExample("PERSIST removes the expiry", true, strs("$k"), strs("SET $k hello EX 60"), "GETEX $k PERSIST")),
		demoEntry("MGET", str, "Return the values of several keys; missing keys give nil", "MGET key [key ...]",
			demoExample("Read two keys and a missing one", false, strs("$a", "$b"), strs("MSET $a 1 $b 2"), "MGET $a $b $missing")),
		demoEntry("MSET", str, "Set several keys at once", "MSET key value [key value ...]",
			demoExample("Create two keys", true, strs("$a", "$b"), nil, "MSET $a 1 $b 2")),
		demoEntry("MSETNX", str, "Set several keys only if none of them exists", "MSETNX key value [key value ...]",
			demoExample("All keys are new", true, strs("$a", "$b"), nil, "MSETNX $a 1 $b 2"),
			demoExample("One key exists, so nothing is set", false, strs("$a", "$b"), strs("SET $a 1"), "MSETNX $a 9 $b 2")),
		demoEntry("MSETEX", str, "Set several keys at once, all or none with NX or XX, with one shared expiry", "MSETEX numkeys key value [key value ...] [NX | XX] [EX seconds | PX ms | EXAT ts | PXAT ts | KEEPTTL]",
			demoExample("Create two keys that expire together", true, strs("$a", "$b"), nil, "MSETEX 2 $a 1 $b 2 EX 60"),
			demoExample("NX sets nothing when one key exists", false, strs("$a", "$b"), strs("SET $a 1"), "MSETEX 2 $a 9 $b 2 NX")),
		demoEntry("DIGEST", str, "Return the XXH3 hash digest of a string value as 16 hex characters", "DIGEST key",
			demoExample("Hash a value", false, strs("$k"), strs("SET $k Hello"), "DIGEST $k")),
		demoEntry("DELEX", str, "Delete a key, optionally only when its value or digest matches", "DELEX key [IFEQ value | IFNE value | IFDEQ digest | IFDNE digest]",
			demoExample("A matching value deletes the key", true, strs("$k"), strs("SET $k Hello"), "DELEX $k IFEQ Hello"),
			demoExample("A different value keeps the key", false, strs("$k"), strs("SET $k Hello"), "DELEX $k IFEQ World"),
			demoExample("Match on the digest instead of the value", true, strs("$k"), strs("SET $k Hello"), "DELEX $k IFDEQ 38e23bf5a2a77616")),
		demoEntry("STRLEN", str, "Return the length of a string value in bytes", "STRLEN key",
			demoExample("Measure a value", false, strs("$k"), strs("SET $k hello"), "STRLEN $k")),
		demoEntry("APPEND", str, "Append to a string, creating it when missing, and return the new length", "APPEND key value",
			demoExample("Extend a value", true, strs("$k"), strs("SET $k hello"), "APPEND $k \" world\"")),
		demoEntry("GETRANGE", str, "Return a slice of a string by byte offsets; negative offsets count from the end", "GETRANGE key start end",
			demoExample("Take the first five bytes", false, strs("$k"), strs("SET $k \"hello world\""), "GETRANGE $k 0 4"),
			demoExample("Negative offsets count from the end", false, strs("$k"), strs("SET $k \"hello world\""), "GETRANGE $k -5 -1")),
		demoEntry("SUBSTR", str, "Older name of GETRANGE", "SUBSTR key start end",
			demoExample("Take the first five bytes", false, strs("$k"), strs("SET $k \"hello world\""), "SUBSTR $k 0 4")),
		demoEntry("SETRANGE", str, "Overwrite part of a string from an offset", "SETRANGE key offset value",
			demoExample("Overwrite the middle", true, strs("$k"), strs("SET $k \"hello world\""), "SETRANGE $k 6 redis"),
			demoExample("Past the end pads with zero bytes", true, strs("$k"), strs("SET $k hi"), "SETRANGE $k 5 !!")),
		demoEntry("INCR", str, "Add one to an integer value, starting from 0 when missing", "INCR key",
			demoExample("Count a visit", true, strs("$hits"), strs("SET $hits 41"), "INCR $hits"),
			demoExample("A missing key starts at 0", true, strs("$hits"), nil, "INCR $hits")),
		demoEntry("DECR", str, "Subtract one from an integer value", "DECR key",
			demoExample("Take one from the stock", true, strs("$stock"), strs("SET $stock 10"), "DECR $stock")),
		demoEntry("INCRBY", str, "Add an integer to an integer value", "INCRBY key increment",
			demoExample("Add 5", true, strs("$score"), strs("SET $score 10"), "INCRBY $score 5")),
		demoEntry("DECRBY", str, "Subtract an integer from an integer value", "DECRBY key decrement",
			demoExample("Subtract 3", true, strs("$score"), strs("SET $score 10"), "DECRBY $score 3")),
		demoEntry("INCRBYFLOAT", str, "Add a floating-point number to a numeric value", "INCRBYFLOAT key increment",
			demoExample("Add a fraction", true, strs("$price"), strs("SET $price 10.50"), "INCRBYFLOAT $price 0.1"),
			demoExample("Exponent notation is accepted", true, strs("$n"), strs("SET $n 5.0e3"), "INCRBYFLOAT $n 200")),
		demoEntry("LCS", str, "Find the longest common subsequence of two strings", "LCS key1 key2 [LEN] [IDX] [MINMATCHLEN len] [WITHMATCHLEN]",
			demoExample("Longest common text", false, strs("$a", "$b"), strs("MSET $a ohmytext $b mynewtext"), "LCS $a $b"),
			demoExample("IDX lists where the matches sit", false, strs("$a", "$b"), strs("MSET $a ohmytext $b mynewtext"), "LCS $a $b IDX MINMATCHLEN 4 WITHMATCHLEN")),

		// Bitmaps.
		demoEntry("SETBIT", bit, "Set or clear one bit of a string and return its old value", "SETBIT key offset value",
			bitsView(demoExample("Set bit 7", true, strs("$bits"), strs("SET $bits \"\\x00\""), "SETBIT $bits 7 1")),
			bitsView(demoExample("Setting a far bit grows the string", true, strs("$bits"), nil, "SETBIT $bits 20 1"))),
		demoEntry("GETBIT", bit, "Return one bit of a string", "GETBIT key offset",
			bitsView(demoExample("Read bit 0", false, strs("$bits"), strs("SET $bits \"\\x80\""), "GETBIT $bits 0"))),
		demoEntry("BITCOUNT", bit, "Count the bits set to 1, optionally within a byte or bit range", "BITCOUNT key [start end [BYTE | BIT]]",
			demoExample("Count all bits", false, strs("$k"), strs("SET $k foobar"), "BITCOUNT $k"),
			demoExample("Only the first byte", false, strs("$k"), strs("SET $k foobar"), "BITCOUNT $k 0 0")),
		demoEntry("BITPOS", bit, "Find the first bit set to 0 or 1", "BITPOS key bit [start [end [BYTE | BIT]]]",
			bitsView(demoExample("First zero bit", false, strs("$bits"), strs("SET $bits \"\\xff\\xf0\\x00\""), "BITPOS $bits 0")),
			bitsView(demoExample("First one bit after byte 1", false, strs("$bits"), strs("SET $bits \"\\x00\\x00\\x10\""), "BITPOS $bits 1 1"))),
		demoEntry("BITOP", bit, "Combine strings bit by bit with AND, OR, XOR, NOT, DIFF, DIFF1, ANDOR or ONE into a destination", "BITOP operation destkey key [key ...]",
			bitsView(demoExample("AND keeps only bits set in both", true, strs("$a", "$b", "$dest"), strs("SET $a \"\\xf0\\x0f\"", "SET $b \"\\x3c\\x3c\""), "BITOP AND $dest $a $b")),
			bitsView(demoExample("NOT flips every bit", true, strs("$a", "$dest"), strs("SET $a \"\\xf0\\x0f\""), "BITOP NOT $dest $a"))),
		demoEntry("BITFIELD", bit, "Read, write and increment integer fields of any width inside a string", "BITFIELD key [GET encoding offset | SET encoding offset value | INCRBY encoding offset increment | OVERFLOW WRAP | SAT | FAIL] ...",
			demoExample("Write and read an 8-bit field", true, strs("$bf"), nil, "BITFIELD $bf SET u8 0 200 GET u8 0"),
			demoExample("INCRBY with OVERFLOW SAT stops at the maximum", true, strs("$bf"), strs("BITFIELD $bf SET u8 0 250"), "BITFIELD $bf OVERFLOW SAT INCRBY u8 0 10")),
		demoEntry("BITFIELD_RO", bit, "Read integer fields of a string without any write", "BITFIELD_RO key GET encoding offset [GET encoding offset ...]",
			demoExample("Read an 8-bit field", false, strs("$bf"), strs("BITFIELD $bf SET u8 0 200"), "BITFIELD_RO $bf GET u8 0")),

		// HyperLogLog.
		demoEntry("PFADD", hll, "Add elements to a HyperLogLog; replies 1 when its estimate changed", "PFADD key [element [element ...]]",
			demoExample("Add three visitors", true, strs("$visitors"), nil, "PFADD $visitors alice bob carol"),
			demoExample("Adding a known element changes nothing", false, strs("$visitors"), strs("PFADD $visitors alice bob"), "PFADD $visitors alice")),
		demoEntry("PFCOUNT", hll, "Estimate how many distinct elements one or more HyperLogLogs hold", "PFCOUNT key [key ...]",
			demoExample("Count distinct visitors", false, strs("$visitors"), strs("PFADD $visitors alice bob carol alice"), "PFCOUNT $visitors")),
		demoEntry("PFMERGE", hll, "Merge HyperLogLogs into a destination", "PFMERGE destkey [sourcekey [sourcekey ...]]",
			demoExample("Union of two days", true, strs("$day1", "$day2", "$both"), strs("PFADD $day1 alice bob", "PFADD $day2 bob carol"), "PFMERGE $both $day1 $day2")),
		demoEntry("PFDEBUG", hll, "Inspect or convert the internal encoding of a HyperLogLog: GETREG, DECODE, ENCODING, TODENSE", "PFDEBUG ENCODING | DECODE | GETREG | TODENSE key",
			demoExample("A new HyperLogLog is sparse", false, strs("$visitors"), strs("PFADD $visitors alice bob"), "PFDEBUG ENCODING $visitors"),
			demoExample("TODENSE converts a sparse HyperLogLog", false, strs("$visitors"), strs("PFADD $visitors alice bob"), "PFDEBUG TODENSE $visitors")),
		demoEntry("PFSELFTEST", hll, "Run the built-in HyperLogLog self test (takes a few seconds)", "PFSELFTEST",
			demoExample("Run the self test", false, nil, nil, "PFSELFTEST")),
	)
}
