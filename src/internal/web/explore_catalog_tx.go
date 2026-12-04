// Catalogue entries for the transaction commands and the scripting commands
// that run on data. Script steps are locked (the explorer does not let them
// be edited). EVALSHA demos load their script in the setup; FCALL demos
// name the library to load in opExample.Library. The SCRIPT and FUNCTION
// administration entries are console cards in explore_catalog_server.go.

package web

import (
	"crypto/sha1"
	"encoding/hex"
)

// incrScript is the script the EVAL and EVALSHA demos run.
const incrScript = "return redis.call('INCR', KEYS[1])"

// peekScript is the read-only script of the EVAL_RO and EVALSHA_RO demos.
const peekScript = "return redis.call('GET', KEYS[1])"

// explorerLibraryName is the library of the FCALL demos. The name is
// distinctive so the demos never touch a library of the user's.
const explorerLibraryName = "distcache_explorer"

// explorerLibrary is the library of the FCALL demos: ex_bump writes, ex_peek
// only reads and is flagged so FCALL_RO accepts it.
const explorerLibrary = "#!lua name=" + explorerLibraryName + "\n" +
	"redis.register_function('ex_bump', function(keys, args) return redis.call('INCRBY', keys[1], args[1]) end)\n" +
	"redis.register_function{function_name='ex_peek', callback=function(keys, args) return redis.call('GET', keys[1]) end, flags={'no-writes'}}"

// sha returns the SHA1 digest of a script in hex, the id EVALSHA takes.
func sha(script string) string {
	h := sha1.Sum([]byte(script))
	return hex.EncodeToString(h[:])
}

// otherExample builds an example whose step lines are run on the main client
// except those listed in other, which run on a second client.
func otherExample(title string, changes bool, watch, setup []string, steps []opStep) opExample {
	return opExample{Title: title, Setup: setup, Watch: watch, Steps: steps, Changes: changes}
}

// libraryExample is a demoExample that needs the explorer library.
func libraryExample(title string, changes bool, watch, setup []string, line string) opExample {
	ex := demoExample(title, changes, watch, setup, line)
	ex.Library = explorerLibrary
	return ex
}

func init() {
	const tx, script = "transaction", "scripting"
	registerOps(
		// Transactions.
		demoEntry("MULTI", tx, "Start queuing commands to run together with EXEC", "MULTI",
			demoExample("Two increments queued, then run", true, strs("$a", "$b"), nil, "MULTI", "INCR $a", "INCR $b", "EXEC")),
		demoEntry("EXEC", tx, "Run every queued command atomically and return all replies", "EXEC",
			demoExample("The replies come back as one list", true, strs("$a", "$b"), strs("SET $a 10"), "MULTI", "INCR $a", "INCR $b", "EXEC")),
		demoEntry("DISCARD", tx, "Throw away the queued commands", "DISCARD",
			demoExample("Nothing queued is run", false, strs("$a"), nil, "MULTI", "SET $a 1", "DISCARD", "GET $a")),
		demoEntry("WATCH", tx, "Make the next EXEC fail if a watched key changes", "WATCH key [key ...]",
			demoExample("Nobody else touches the key, so EXEC runs", true, strs("$a"), strs("SET $a 10"), "WATCH $a", "GET $a", "MULTI", "INCR $a", "EXEC"),
			otherExample("Another client changes the key, so EXEC gives nil", true, strs("$a"), strs("SET $a 10"), []opStep{
				{Line: "WATCH $a"}, {Line: "SET $a 99", Other: true}, {Line: "MULTI"}, {Line: "INCR $a"}, {Line: "EXEC"}})),
		demoEntry("UNWATCH", tx, "Forget every watched key", "UNWATCH",
			otherExample("After UNWATCH the other client's change is ignored", true, strs("$a"), strs("SET $a 10"), []opStep{
				{Line: "WATCH $a"}, {Line: "UNWATCH"}, {Line: "SET $a 99", Other: true}, {Line: "MULTI"}, {Line: "INCR $a"}, {Line: "EXEC"}})),

		// Scripting that runs on data.
		demoEntry("EVAL", script, "Run a Lua script atomically", "EVAL script numkeys [key [key ...]] [arg [arg ...]]",
			demoExample("Increment a key from a script", true, strs("$c"), strs("SET $c 41"), `EVAL "`+incrScript+`" 1 $c`)),
		demoEntry("EVAL_RO", script, "Run a Lua script that may only read", "EVAL_RO script numkeys [key [key ...]] [arg [arg ...]]",
			demoExample("Read a key from a script", false, strs("$c"), strs("SET $c 41"), `EVAL_RO "`+peekScript+`" 1 $c`)),
		demoEntry("EVALSHA", script, "Run a script already in the script cache, by its SHA1", "EVALSHA sha1 numkeys [key [key ...]] [arg [arg ...]]",
			demoExample("Load a script, then run it by digest", true, strs("$c"), strs("SET $c 41", `SCRIPT LOAD "`+incrScript+`"`), "EVALSHA "+sha(incrScript)+" 1 $c")),
		demoEntry("EVALSHA_RO", script, "Run a cached script by SHA1 when it may only read", "EVALSHA_RO sha1 numkeys [key [key ...]] [arg [arg ...]]",
			demoExample("Load a script, then read by digest", false, strs("$c"), strs("SET $c 41", `SCRIPT LOAD "`+peekScript+`"`), "EVALSHA_RO "+sha(peekScript)+" 1 $c")),
		demoEntry("FCALL", script, "Call a function from a loaded library", "FCALL function numkeys [key [key ...]] [arg [arg ...]]",
			libraryExample("Call ex_bump from the explorer library", true, strs("$c"), strs("SET $c 41"), "FCALL ex_bump 1 $c 5")),
		demoEntry("FCALL_RO", script, "Call a function that is flagged no-writes", "FCALL_RO function numkeys [key [key ...]] [arg [arg ...]]",
			libraryExample("Call ex_peek from the explorer library", false, strs("$c"), strs("SET $c 41"), "FCALL_RO ex_peek 1 $c")),
	)
}
