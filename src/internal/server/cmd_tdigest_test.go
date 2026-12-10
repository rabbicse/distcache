// Integration tests for the t-digest commands (TDIGEST.*). Expected replies
// are RedisBloom 8.4's, taken from its source (src/rm_tdigest.c) and its test
// suite (tests/flow/test_tdigest.py).
package server_test

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

const (
	tdNoKey      = "-ERR T-Digest: key does not exist"
	tdParseVal   = "-ERR T-Digest: error parsing val parameter"
	tdFinite     = "-ERR T-Digest: val parameter needs to be a finite number"
	tdParseComp  = "-ERR T-Digest: error parsing compression parameter"
	tdCompSign   = "-ERR T-Digest: compression parameter needs to be a positive integer"
	tdKeyword    = "-ERR T-Digest: wrong keyword"
	tdCutRange   = "-ERR T-Digest: low_cut_percentile and high_cut_percentile should be in [0,1]"
	tdCutOrder   = "-ERR T-Digest: low_cut_percentile should be lower than high_cut_percentile"
	tdNumKeysBad = "-ERR T-Digest: numkeys needs to be a positive integer"
)

// tdInfo is the RESP2 TDIGEST.INFO reply for the given counters.
func tdInfo(compression, capacity, merged, unmerged, mergedW, unmergedW, compressions, memory int) string {
	n := strconv.Itoa
	return "*[+Compression, :" + n(compression) + ", +Capacity, :" + n(capacity) +
		", +Merged nodes, :" + n(merged) + ", +Unmerged nodes, :" + n(unmerged) +
		", +Merged weight, :" + n(mergedW) + ", +Unmerged weight, :" + n(unmergedW) +
		", +Observations, :" + n(mergedW+unmergedW) + ", +Total compressions, :" + n(compressions) +
		", +Memory usage, :" + n(memory) + "]"
}

// tdOneToTen is TDIGEST.ADD of the integers 1 to 10 into key.
func tdOneToTen(key string) []string {
	return []string{"TDIGEST.ADD", key, "1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}
}

var tdScript = []testutil.Step{
	// TDIGEST.CREATE.
	testutil.S("+OK", "TDIGEST.CREATE", "t"),
	testutil.S(tdInfo(100, 610, 0, 0, 0, 0, 0, 9768), "TDIGEST.INFO", "t"),
	testutil.S("-ERR T-Digest: key already exists", "TDIGEST.CREATE", "t"),
	testutil.S("-ERR T-Digest: key already exists", "TDIGEST.CREATE", "t", "bad", "x"),
	testutil.S("+OK", "TDIGEST.CREATE", "c", "compression", "500"),
	testutil.S(tdInfo(500, 3010, 0, 0, 0, 0, 0, 48168), "TDIGEST.INFO", "c"),
	testutil.S(arityErr("tdigest.create"), "TDIGEST.CREATE"),
	testutil.S(arityErr("tdigest.create"), "TDIGEST.CREATE", "x", "compression"),
	testutil.S(arityErr("tdigest.create"), "TDIGEST.CREATE", "x", "compression", "1", "2"),
	testutil.S(tdKeyword, "TDIGEST.CREATE", "x", "string", "100"),
	testutil.S(tdParseComp, "TDIGEST.CREATE", "x", "COMPRESSION", "a"),
	testutil.S(tdParseComp, "TDIGEST.CREATE", "x", "COMPRESSION", "100000000000000000000"),
	// The keyword is searched in both positions, the value is always last.
	testutil.S(tdParseComp, "TDIGEST.CREATE", "x", "100", "COMPRESSION"),
	testutil.S(tdCompSign, "TDIGEST.CREATE", "x", "COMPRESSION", "0"),
	testutil.S(tdCompSign, "TDIGEST.CREATE", "x", "COMPRESSION", "-1"),
	testutil.S("-ERR T-Digest: allocation failed", "TDIGEST.CREATE", "x", "COMPRESSION", "100000000000000000"),
	testutil.S(":0", "EXISTS", "x"),

	// An empty sketch.
	testutil.S(`"nan"`, "TDIGEST.MIN", "t"),
	testutil.S(`"nan"`, "TDIGEST.MAX", "t"),
	testutil.S(`*["nan", "nan"]`, "TDIGEST.QUANTILE", "t", "0", "0.5"),
	testutil.S(`*["nan"]`, "TDIGEST.CDF", "t", "1"),
	testutil.S(`*[:-2, :-2]`, "TDIGEST.RANK", "t", "0", "1"),
	testutil.S(`*[:-2, :-2]`, "TDIGEST.REVRANK", "t", "0", "1"),
	testutil.S(`*["nan", "nan"]`, "TDIGEST.BYRANK", "t", "0", "1"),
	testutil.S(`*["nan"]`, "TDIGEST.BYREVRANK", "t", "0"),
	testutil.S(`"nan"`, "TDIGEST.TRIMMED_MEAN", "t", "0.2", "0.8"),

	// TDIGEST.ADD.
	testutil.S("+OK", tdOneToTen("t")...),
	testutil.S(tdInfo(100, 610, 0, 10, 0, 10, 0, 9768), "TDIGEST.INFO", "t"),
	testutil.S(tdParseVal, "TDIGEST.ADD", "t", "a", "5"),
	testutil.S(tdParseVal, "TDIGEST.ADD", "t", "5", "a"),
	testutil.S(tdParseVal, "TDIGEST.ADD", "t", "nan"),
	testutil.S(tdParseVal, "TDIGEST.ADD", "t", "1e999"),
	testutil.S(tdFinite, "TDIGEST.ADD", "t", "5", "inf"),
	testutil.S(tdFinite, "TDIGEST.ADD", "t", "-inf"),
	testutil.S(tdFinite, "TDIGEST.ADD", "t", "+inf", "a"),
	testutil.S(arityErr("tdigest.add"), "TDIGEST.ADD", "t"),
	testutil.S(tdNoKey, "TDIGEST.ADD", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.ADD", "missing", "a"),
	testutil.S(tdInfo(100, 610, 0, 10, 0, 10, 0, 9768), "TDIGEST.INFO", "t"),

	// Queries. The first one that needs centroids merges the buffer.
	testutil.S(`"1"`, "TDIGEST.MIN", "t"),
	testutil.S(`"10"`, "TDIGEST.MAX", "t"),
	testutil.S(`*["1", "6", "10"]`, "TDIGEST.QUANTILE", "t", "0", "0.5", "1"),
	testutil.S(tdInfo(100, 610, 10, 0, 10, 0, 1, 9768), "TDIGEST.INFO", "t"),
	testutil.S(`*["10", "1", "6"]`, "TDIGEST.QUANTILE", "t", "1", "0", "0.5"),
	testutil.S(`*["0", "0.05", "0.45", "0.5", "0.95", "1", "1", "0"]`, "TDIGEST.CDF", "t", "0", "1", "5", "5.5", "10", "11", "inf", "-inf"),
	testutil.S(`*[:-1, :0, :4, :9, :10, :10, :-1]`, "TDIGEST.RANK", "t", "0", "1", "5", "10", "11", "inf", "-inf"),
	testutil.S(`*[:10, :9, :5, :0, :-1]`, "TDIGEST.REVRANK", "t", "0", "1", "5", "10", "11"),
	testutil.S(`*["1", "10", "inf", "inf"]`, "TDIGEST.BYRANK", "t", "0", "9", "10", "100"),
	testutil.S(`*["10", "1", "-inf", "-inf"]`, "TDIGEST.BYREVRANK", "t", "0", "9", "10", "9223372036854775807"),
	testutil.S(`"5.5"`, "TDIGEST.TRIMMED_MEAN", "t", "0.1", "0.9"),
	testutil.S(`"5.5"`, "TDIGEST.TRIMMED_MEAN", "t", "0", "1"),

	// Query errors.
	testutil.S("-ERR T-Digest: error parsing quantile", "TDIGEST.QUANTILE", "t", "0.5", "a"),
	testutil.S("-ERR T-Digest: error parsing quantile", "TDIGEST.QUANTILE", "t", "nan"),
	testutil.S("-ERR T-Digest: quantile should be in [0,1]", "TDIGEST.QUANTILE", "t", "-0.5"),
	testutil.S("-ERR T-Digest: quantile should be in [0,1]", "TDIGEST.QUANTILE", "t", "1.1"),
	testutil.S("-ERR T-Digest: quantile should be in [0,1]", "TDIGEST.QUANTILE", "t", "inf"),
	testutil.S("-ERR T-Digest: error parsing cdf", "TDIGEST.CDF", "t", "1", "foo"),
	testutil.S("-ERR T-Digest: error parsing cdf", "TDIGEST.CDF", "t", "nan"),
	testutil.S("-ERR T-Digest: error parsing value", "TDIGEST.RANK", "t", "nan"),
	testutil.S("-ERR T-Digest: error parsing value", "TDIGEST.REVRANK", "t", "1.5", "a"),
	testutil.S("-ERR T-Digest: error parsing rank", "TDIGEST.BYRANK", "t", "0.5"),
	testutil.S("-ERR T-Digest: error parsing rank", "TDIGEST.BYREVRANK", "t", "a"),
	testutil.S("-ERR T-Digest: rank needs to be non negative", "TDIGEST.BYRANK", "t", "-1"),
	testutil.S("-ERR T-Digest: rank needs to be non negative", "TDIGEST.BYREVRANK", "t", "1", "-1"),
	testutil.S("-ERR T-Digest: error parsing low_cut_percentile", "TDIGEST.TRIMMED_MEAN", "t", "a", "a"),
	testutil.S("-ERR T-Digest: error parsing high_cut_percentile", "TDIGEST.TRIMMED_MEAN", "t", "0.1", "a"),
	testutil.S(tdCutRange, "TDIGEST.TRIMMED_MEAN", "t", "10", "20"),
	testutil.S(tdCutRange, "TDIGEST.TRIMMED_MEAN", "t", "-0.1", "0.5"),
	testutil.S(tdCutOrder, "TDIGEST.TRIMMED_MEAN", "t", "0.9", "0.1"),
	testutil.S(tdCutOrder, "TDIGEST.TRIMMED_MEAN", "t", "0.1", "0.1"),
	testutil.S(arityErr("tdigest.min"), "TDIGEST.MIN", "t", "1"),
	testutil.S(arityErr("tdigest.max"), "TDIGEST.MAX"),
	testutil.S(arityErr("tdigest.info"), "TDIGEST.INFO", "t", "1"),
	testutil.S(arityErr("tdigest.quantile"), "TDIGEST.QUANTILE", "t"),
	testutil.S(arityErr("tdigest.cdf"), "TDIGEST.CDF", "t"),
	testutil.S(arityErr("tdigest.rank"), "TDIGEST.RANK", "t"),
	testutil.S(arityErr("tdigest.revrank"), "TDIGEST.REVRANK", "t"),
	testutil.S(arityErr("tdigest.byrank"), "TDIGEST.BYRANK", "t"),
	testutil.S(arityErr("tdigest.byrevrank"), "TDIGEST.BYREVRANK", "t"),
	testutil.S(arityErr("tdigest.trimmed_mean"), "TDIGEST.TRIMMED_MEAN", "t", "1"),
	testutil.S(arityErr("tdigest.reset"), "TDIGEST.RESET", "t", "1"),

	// A missing key and a key of another type are errors everywhere.
	testutil.S(tdNoKey, "TDIGEST.RESET", "missing"),
	testutil.S(tdNoKey, "TDIGEST.MIN", "missing"),
	testutil.S(tdNoKey, "TDIGEST.MAX", "missing"),
	testutil.S(tdNoKey, "TDIGEST.INFO", "missing"),
	testutil.S(tdNoKey, "TDIGEST.QUANTILE", "missing", "0.5"),
	testutil.S(tdNoKey, "TDIGEST.CDF", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.RANK", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.REVRANK", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.BYRANK", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.BYREVRANK", "missing", "1"),
	testutil.S(tdNoKey, "TDIGEST.TRIMMED_MEAN", "missing", "0", "1"),
	testutil.S("+OK", "SET", "str", "v"),
	testutil.S(wrongType, "TDIGEST.CREATE", "str"),
	testutil.S(wrongType, "TDIGEST.RESET", "str"),
	testutil.S(wrongType, "TDIGEST.ADD", "str", "1"),
	testutil.S(wrongType, "TDIGEST.MIN", "str"),
	testutil.S(wrongType, "TDIGEST.MAX", "str"),
	testutil.S(wrongType, "TDIGEST.INFO", "str"),
	testutil.S(wrongType, "TDIGEST.QUANTILE", "str", "0.5"),
	testutil.S(wrongType, "TDIGEST.CDF", "str", "1"),
	testutil.S(wrongType, "TDIGEST.RANK", "str", "1"),
	testutil.S(wrongType, "TDIGEST.REVRANK", "str", "1"),
	testutil.S(wrongType, "TDIGEST.BYRANK", "str", "1"),
	testutil.S(wrongType, "TDIGEST.BYREVRANK", "str", "1"),
	testutil.S(wrongType, "TDIGEST.TRIMMED_MEAN", "str", "0", "1"),
	testutil.S(wrongType, "GET", "t"),

	// TDIGEST.MERGE: a new destination takes the largest compression.
	testutil.S("+OK", "TDIGEST.CREATE", "a", "COMPRESSION", "100"),
	testutil.S("+OK", "TDIGEST.CREATE", "b", "COMPRESSION", "200"),
	testutil.S("+OK", "TDIGEST.ADD", "a", "1", "2"),
	testutil.S("+OK", "TDIGEST.ADD", "b", "3", "4", "5"),
	testutil.S("+OK", "TDIGEST.MERGE", "m", "2", "a", "b"),
	// Each source after the first merges what the result holds so far.
	testutil.S(tdInfo(200, 1210, 2, 3, 2, 3, 1, 19368), "TDIGEST.INFO", "m"),
	// Merging compressed the sources.
	testutil.S(tdInfo(100, 610, 2, 0, 2, 0, 1, 9768), "TDIGEST.INFO", "a"),
	testutil.S(`"1"`, "TDIGEST.MIN", "m"),
	testutil.S(`"5"`, "TDIGEST.MAX", "m"),
	// An existing destination keeps its compression and its observations.
	testutil.S("+OK", "TDIGEST.CREATE", "d", "COMPRESSION", "55"),
	testutil.S("+OK", "TDIGEST.ADD", "d", "100"),
	testutil.S("+OK", "TDIGEST.MERGE", "d", "2", "a", "b"),
	testutil.S(tdInfo(55, 340, 3, 3, 3, 3, 1, 5448), "TDIGEST.INFO", "d"),
	testutil.S(`"100"`, "TDIGEST.MAX", "d"),
	// COMPRESSION sets it; OVERRIDE drops the old observations.
	testutil.S("+OK", "TDIGEST.MERGE", "d", "1", "a", "compression", "500"),
	testutil.S(tdInfo(500, 3010, 6, 2, 6, 2, 1, 48168), "TDIGEST.INFO", "d"),
	testutil.S("+OK", "TDIGEST.MERGE", "d", "2", "a", "b", "override"),
	testutil.S(tdInfo(200, 1210, 2, 3, 2, 3, 1, 19368), "TDIGEST.INFO", "d"),
	testutil.S("+OK", "TDIGEST.MERGE", "d", "1", "a", "OVERRIDE", "COMPRESSION", "50", "ignored"),
	testutil.S(tdInfo(50, 310, 0, 2, 0, 2, 0, 4968), "TDIGEST.INFO", "d"),
	// The destination may be a source: it is then counted twice, unless
	// OVERRIDE is given.
	testutil.S("+OK", "TDIGEST.MERGE", "a", "1", "a"),
	testutil.S(`*[:4]`, "TDIGEST.RANK", "a", "100"),
	testutil.S("+OK", "TDIGEST.MERGE", "a", "2", "a", "a", "OVERRIDE"),
	testutil.S(`*[:8]`, "TDIGEST.RANK", "a", "100"),
	// A merge replaces the key, so its TTL goes.
	testutil.S(":1", "EXPIRE", "d", "100"),
	testutil.S("+OK", "TDIGEST.MERGE", "d", "1", "b"),
	testutil.S(":-1", "TTL", "d"),
	// Adding keeps it.
	testutil.S(":1", "EXPIRE", "d", "100"),
	testutil.S("+OK", "TDIGEST.ADD", "d", "1"),
	testutil.S(":100", "TTL", "d"),

	// TDIGEST.MERGE errors; none of them creates the destination.
	testutil.S(arityErr("tdigest.merge"), "TDIGEST.MERGE", "x", "1"),
	testutil.S("-ERR T-Digest: error parsing numkeys", "TDIGEST.MERGE", "x", "one", "a"),
	testutil.S(tdNumKeysBad, "TDIGEST.MERGE", "x", "0", "a"),
	testutil.S(tdNumKeysBad, "TDIGEST.MERGE", "x", "-1", "a"),
	testutil.S(arityErr("tdigest.merge"), "TDIGEST.MERGE", "x", "2", "a"),
	testutil.S(arityErr("tdigest.merge"), "TDIGEST.MERGE", "x", "9223372036854775807", "a"),
	testutil.S(tdKeyword, "TDIGEST.MERGE", "x", "1", "a", "extra"),
	testutil.S(tdKeyword, "TDIGEST.MERGE", "x", "1", "a", "bad_keyword", "500"),
	testutil.S(arityErr("tdigest.merge"), "TDIGEST.MERGE", "x", "1", "a", "COMPRESSION"),
	testutil.S(tdParseComp, "TDIGEST.MERGE", "x", "1", "a", "COMPRESSION", "a"),
	testutil.S(tdCompSign, "TDIGEST.MERGE", "x", "1", "a", "COMPRESSION", "0"),
	testutil.S("-ERR T-Digest: allocation of destination digest failed", "TDIGEST.MERGE", "x", "1", "a", "COMPRESSION", "1000000000000000000"),
	testutil.S(tdNoKey, "TDIGEST.MERGE", "x", "2", "a", "missing"),
	testutil.S(tdNoKey, "TDIGEST.MERGE", "x", "5", "x", "x", "x", "x", "x", "COMPRESSION", "3"),
	testutil.S(wrongType, "TDIGEST.MERGE", "x", "2", "a", "str"),
	testutil.S(wrongType, "TDIGEST.MERGE", "str", "1", "a"),
	testutil.S(":0", "EXISTS", "x"),

	// TDIGEST.RESET keeps the compression.
	testutil.S("+OK", "TDIGEST.RESET", "t"),
	testutil.S(tdInfo(100, 610, 0, 0, 0, 0, 0, 9768), "TDIGEST.INFO", "t"),
	testutil.S(`"nan"`, "TDIGEST.MIN", "t"),

	// One observation is never merged into a centroid upstream, so queries
	// on centroids see nothing.
	testutil.S("+OK", "TDIGEST.ADD", "t", "7"),
	testutil.S(`"7"`, "TDIGEST.MIN", "t"),
	testutil.S(`*["nan"]`, "TDIGEST.QUANTILE", "t", "0.5"),
	testutil.S(`*["7", "inf"]`, "TDIGEST.BYRANK", "t", "0", "1"),

	// Generic commands see the module type.
	testutil.S("+TDIS-TYPE", "TYPE", "m"),
	testutil.S(`"raw"`, "OBJECT", "ENCODING", "m"),
	testutil.S(`*["0", *["m"]]`, "SCAN", "0", "MATCH", "m", "TYPE", "tdis-type", "COUNT", "1000"),
	testutil.S(":1", "COPY", "m", "mcopy"),
	testutil.S("+OK", "TDIGEST.ADD", "mcopy", "1000"),
	testutil.S(`"5"`, "TDIGEST.MAX", "m"),
	testutil.S("+OK", "RENAME", "mcopy", "mrenamed"),
	testutil.S(`"1000"`, "TDIGEST.MAX", "mrenamed"),
	testutil.S(":1", "DEL", "mrenamed"),
}

func TestTDigest_Script(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), tdScript)
}

// TestTDigest_RankGoldens replays test_tdigest_rank_and_revrank and
// test_tdigest_byrevrank of RedisBloom.
func TestTDigest_RankGoldens(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "TDIGEST.CREATE", "t", "COMPRESSION", "1000"),
		testutil.S("+OK", "TDIGEST.ADD", "t", "1", "2", "2", "3", "3", "3", "4", "4", "4", "4", "5", "5", "5", "5", "5"),
		testutil.S(`*[:-1, :0, :2, :4, :8, :12, :15]`, "TDIGEST.RANK", "t", "0", "1", "2", "3", "4", "5", "6"),
		testutil.S(`*[:15, :14, :13, :10, :7, :2, :-1]`, "TDIGEST.REVRANK", "t", "0", "1", "2", "3", "4", "5", "6"),
		testutil.S(`*["5", "5", "5", "5", "5", "4", "4", "4", "4", "3", "3", "3", "2", "2", "1", "-inf"]`,
			"TDIGEST.BYREVRANK", "t", "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15"),
		testutil.S(`*["inf", "5", "5", "5", "5", "5", "4", "4", "4", "4", "3", "3", "3", "2", "2", "1"]`,
			"TDIGEST.BYRANK", "t", "15", "14", "13", "12", "11", "10", "9", "8", "7", "6", "5", "4", "3", "2", "1", "0"),
		testutil.S("+OK", "TDIGEST.CREATE", "s", "COMPRESSION", "1000"),
		testutil.S("+OK", "TDIGEST.ADD", "s", "10", "20", "30", "40", "50", "60"),
		testutil.S(`*[:-1, :0, :1, :2, :3, :4, :5, :6]`, "TDIGEST.RANK", "s", "0", "10", "20", "30", "40", "50", "60", "70"),
	})
}

func TestTDigest_RESP3(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("HELLO", "3")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "TDIGEST.CREATE", "t"),
		testutil.S(",nan", "TDIGEST.MIN", "t"),
		testutil.S(",nan", "TDIGEST.MAX", "t"),
		testutil.S(",nan", "TDIGEST.TRIMMED_MEAN", "t", "0", "1"),
		testutil.S("*[:-2]", "TDIGEST.RANK", "t", "1"),
		testutil.S("+OK", tdOneToTen("t")...),
		testutil.S(",1", "TDIGEST.MIN", "t"),
		testutil.S(",5.5", "TDIGEST.TRIMMED_MEAN", "t", "0.1", "0.9"),
		testutil.S("*[,1, ,6, ,10]", "TDIGEST.QUANTILE", "t", "0", "0.5", "1"),
		testutil.S("*[,0.05, ,0.45]", "TDIGEST.CDF", "t", "1", "5"),
		testutil.S("*[:0, :4]", "TDIGEST.RANK", "t", "1", "5"),
		testutil.S("*[:9, :5]", "TDIGEST.REVRANK", "t", "1", "5"),
		testutil.S("*[,1, ,inf]", "TDIGEST.BYRANK", "t", "0", "10"),
		testutil.S("*[,10, ,-inf]", "TDIGEST.BYREVRANK", "t", "0", "10"),
		testutil.S(`%[+Compression, :100, +Capacity, :610, +Merged nodes, :10, +Unmerged nodes, :0, +Merged weight, :10, +Unmerged weight, :0, +Observations, :10, +Total compressions, :1, +Memory usage, :9768]`, "TDIGEST.INFO", "t"),
	})
}

// TestTDigest_CommandFlags checks COMMAND INFO against RedisBloom 8.4's
// registration (rm_tdigest.c, RegisterCommand(ctx, name, cmd, mode, acl) with
// " tdigest" appended to acl).
func TestTDigest_CommandFlags(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const (
		write = "*[+write, +denyoom, +module]"
		read  = "*[+readonly, +module]"
		rfast = "*[+@read, +@fast, +@tdigest]"
	)
	for _, w := range []struct {
		name, arity, flags, acl string
	}{
		{"tdigest.create", ":-2", write, "*[+@write, +@fast, +@tdigest]"},
		{"tdigest.add", ":-3", write, "*[+@write, +@tdigest]"},
		{"tdigest.reset", ":2", write, "*[+@write, +@fast, +@tdigest]"},
		{"tdigest.merge", ":-4", "*[+write, +denyoom, +module, +movablekeys]", "*[+@write, +@tdigest]"},
		{"tdigest.min", ":2", read, rfast},
		{"tdigest.max", ":2", read, rfast},
		{"tdigest.quantile", ":-3", read, rfast},
		{"tdigest.byrank", ":-3", read, rfast},
		{"tdigest.byrevrank", ":-3", read, rfast},
		{"tdigest.rank", ":-3", read, rfast},
		{"tdigest.revrank", ":-3", read, rfast},
		{"tdigest.cdf", ":-3", read, rfast},
		{"tdigest.trimmed_mean", ":4", read, "*[+@read, +@tdigest]"},
		{"tdigest.info", ":2", read, rfast},
	} {
		v, err := c.Do("COMMAND", "INFO", w.name)
		if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) < 7 {
			t.Fatalf("COMMAND INFO %s: %v %v", w.name, v, err)
		}
		info := v.Elems[0].Elems
		for i, want := range map[int]string{1: w.arity, 2: w.flags, 3: ":1", 4: ":1", 5: ":1", 6: w.acl} {
			if got := testutil.Render(info[i], false); got != want {
				t.Errorf("%s field %d = %s, want %s", w.name, i, got, want)
			}
		}
	}
	all := `*["tdigest.add", "tdigest.byrank", "tdigest.byrevrank", "tdigest.cdf", "tdigest.create", "tdigest.info", "tdigest.max", "tdigest.merge", "tdigest.min", "tdigest.quantile", "tdigest.rank", "tdigest.reset", "tdigest.revrank", "tdigest.trimmed_mean"]`
	for _, args := range [][]string{{"COMMAND", "LIST", "FILTERBY", "ACLCAT", "tdigest"}, {"ACL", "CAT", "tdigest"}} {
		if got := testutil.Render(must(c.Do(args...)), true); got != all {
			t.Errorf("%v: %s", args, got)
		}
	}
	if got := c.DoS("COMMAND", "LIST", "FILTERBY", "MODULE", "bf"); !strings.Contains(got, `"tdigest.merge"`) {
		t.Errorf("FILTERBY MODULE bf: %s", got)
	}
}

func TestTDigest_CommandDocs(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	got := c.DoS("COMMAND", "DOCS", "tdigest.merge")
	for _, want := range []string{
		`"summary", "Merges multiple t-digest sketches into a single sketch"`, `"since", "2.4.0"`, `"module", "bf"`,
		`"destination-key"`, `"numkeys"`, `"source-key"`, `"compression_block"`, `"compression_token"`, `"OVERRIDE"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("COMMAND DOCS tdigest.merge lacks %s: %s", want, got)
		}
	}
	for name, arg := range map[string]string{
		"tdigest.byrank": `"rank"`, "tdigest.byrevrank": `"reverse_rank"`, "tdigest.quantile": `"quantile"`,
		"tdigest.trimmed_mean": `"low_cut_quantile"`, "tdigest.create": `"compression_block"`,
	} {
		if got := c.DoS("COMMAND", "DOCS", name); !strings.Contains(got, arg) {
			t.Errorf("COMMAND DOCS %s lacks %s: %s", name, arg, got)
		}
	}
}

// TestTDigest_MergeKeys: every source of a merge is a key, for GETKEYS and
// for ACL checks.
func TestTDigest_MergeKeys(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["d", "a", "b"]`, "COMMAND", "GETKEYS", "TDIGEST.MERGE", "d", "2", "a", "b"),
		testutil.S(`*["d", "a"]`, "COMMAND", "GETKEYS", "TDIGEST.MERGE", "d", "1", "a", "COMPRESSION", "10", "OVERRIDE"),
		testutil.S("+OK", "TDIGEST.CREATE", "ok:src"),
		testutil.S("+OK", "TDIGEST.CREATE", "secret"),
		testutil.S("+OK", "ACL", "SETUSER", "u", "on", ">pw", "~ok:*", "+@all"),
		testutil.S("+OK", "AUTH", "u", "pw"),
		testutil.S("+OK", "TDIGEST.MERGE", "ok:dst", "1", "ok:src"),
	})
	for _, args := range [][]string{
		{"TDIGEST.MERGE", "ok:dst", "2", "ok:src", "secret"},
		{"TDIGEST.MERGE", "secret", "1", "ok:src"},
		{"TDIGEST.QUANTILE", "secret", "0.5"},
	} {
		if got := c.DoS(args...); !strings.HasPrefix(got, "-NOPERM") {
			t.Errorf("%v: %s", args, got)
		}
	}
}

func TestTDigest_MultiExecAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "TDIGEST.CREATE", "t"),
		testutil.S("+QUEUED", "TDIGEST.ADD", "t", "1", "2", "3"),
		testutil.S("+QUEUED", "TDIGEST.MERGE", "m", "1", "t"),
		testutil.S("+QUEUED", "TDIGEST.MAX", "m"),
		testutil.S(`*[+OK, +OK, +OK, "3"]`, "EXEC"),
		testutil.S(`"1"`, "EVAL", "return redis.call('TDIGEST.MIN', KEYS[1])", "1", "t"),
		testutil.S(`*["1", "3"]`, "EVAL", "return redis.call('TDIGEST.QUANTILE', KEYS[1], 0, 1)", "1", "t"),
		testutil.S("+OK", "EVAL", "return redis.call('TDIGEST.MERGE', KEYS[1], 2, KEYS[2], KEYS[3])", "3", "z", "t", "m"),
		testutil.S("*[:6]", "TDIGEST.RANK", "z", "100"),
		// WATCH sees a write.
		testutil.S("+OK", "WATCH", "t"),
		testutil.S("+OK", "TDIGEST.ADD", "t", "4"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "PING"),
		testutil.S("(nil-array)", "EXEC"),
	})
}

// tdState is what a client can see of the digest at key.
func tdState(c *testutil.Client, key string) string {
	// QUANTILE first: it merges the buffer, so INFO's node counts agree.
	q := c.DoS("TDIGEST.QUANTILE", key, "0", "0.1", "0.5", "0.9", "1")
	return q + c.DoS("TDIGEST.MIN", key) + c.DoS("TDIGEST.MAX", key) + c.DoS("TDIGEST.RANK", key, "50")
}

// tdFill creates a digest at key holding n values.
func tdFill(c *testutil.Client, key string, n int) {
	c.DoS("TDIGEST.CREATE", key)
	args := []string{"TDIGEST.ADD", key}
	for i := range n {
		args = append(args, strconv.Itoa((i*7919)%1009))
	}
	c.DoS(args...)
}

func TestTDigest_DumpRestoreReloadDigest(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	tdFill(c, "t", 5000)
	c.DoS("TDIGEST.CREATE", "one")
	c.DoS("TDIGEST.ADD", "one", "42")
	c.DoS("TDIGEST.CREATE", "empty", "COMPRESSION", "7")
	v, err := c.Do("DUMP", "t")
	if err != nil || v.Type != '$' || v.Null {
		t.Fatalf("DUMP: %v %v", v, err)
	}
	if got := c.DoS("RESTORE", "copy", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	want := tdState(c, "t")
	if got := tdState(c, "copy"); got != want {
		t.Fatalf("restored: %s, want %s", got, want)
	}
	bad := append([]byte(nil), v.Str...)
	bad[3] ^= 0xff
	if got := c.DoS("RESTORE", "bad", "0", string(bad)); !strings.HasPrefix(got, "-ERR") {
		t.Fatalf("corrupt RESTORE: %s", got)
	}
	digest := c.DoS("DEBUG", "DIGEST")
	info := c.DoS("TDIGEST.INFO", "t")
	if got := c.DoS("DEBUG", "RELOAD"); got != "+OK" {
		t.Fatalf("DEBUG RELOAD: %s", got)
	}
	if got := c.DoS("DEBUG", "DIGEST"); got != digest {
		t.Fatalf("digest changed across reload: %s vs %s", got, digest)
	}
	if got := c.DoS("TDIGEST.INFO", "t"); got != info {
		t.Fatalf("info after reload: %s, want %s", got, info)
	}
	if got := tdState(c, "t"); got != want {
		t.Fatalf("after reload: %s, want %s", got, want)
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*["42", "inf"]`, "TDIGEST.BYRANK", "one", "0", "1"),
		testutil.S(tdInfo(7, 52, 0, 0, 0, 0, 0, 840), "TDIGEST.INFO", "empty"),
	})
	if got := c.DoS("MEMORY", "USAGE", "t"); !strings.HasPrefix(got, ":") || got == ":0" {
		t.Fatalf("MEMORY USAGE: %s", got)
	}
}

// TestTDigest_LargeDump covers the streamed DUMP of a value over 1 MiB, which
// asks for the size before encoding.
func TestTDigest_LargeDump(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("TDIGEST.CREATE", "big", "COMPRESSION", "1000000")
	args := []string{"TDIGEST.ADD", "big"}
	for i := range 10000 {
		args = append(args, strconv.Itoa(i))
	}
	for range 10 {
		c.DoS(args...)
	}
	v, err := c.Do("DUMP", "big")
	if err != nil || len(v.Str) < 1<<20 {
		t.Fatalf("DUMP: %d bytes, %v", len(v.Str), err)
	}
	if got := c.DoS("RESTORE", "copy", "0", string(v.Str)); got != "+OK" {
		t.Fatalf("RESTORE: %s", got)
	}
	if got, want := tdState(c, "copy"), tdState(c, "big"); got != want {
		t.Fatalf("restored: %s, want %s", got, want)
	}
}

// TestTDigest_ConcurrentReads: queries share the shard read lock although the
// first of them merges the buffer. Run with -race.
func TestTDigest_ConcurrentReads(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	cmds := [][]string{
		{"TDIGEST.QUANTILE", "t", "0.5"}, {"TDIGEST.INFO", "t"}, {"TDIGEST.CDF", "t", "5"},
		{"DUMP", "t"}, {"TDIGEST.MIN", "t"}, {"COPY", "t", "t2", "REPLACE"},
	}
	var wg sync.WaitGroup
	for _, args := range cmds {
		wg.Add(1)
		w := testutil.MustDial(t, addr)
		go func() {
			defer wg.Done()
			for range 100 {
				if got := w.DoS(args...); strings.HasPrefix(got, "-ERR") && !strings.Contains(got, "does not exist") && !strings.Contains(got, "no such key") {
					t.Errorf("%v: %s", args, got)
					return
				}
			}
		}()
	}
	for range 20 {
		tdFill(c, "t", 200)
		c.DoS("DEL", "t")
	}
	wg.Wait()
}

func TestTDigest_ReplicationAndAOF(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	tdFill(m, "pre", 300)
	// A full sync sends the sketch merged, while the master keeps its buffer
	// until a query. Query first so both continue from the same state.
	tdState(m, "pre")

	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	waitDBSize(t, r, 1)
	// Writes after the full sync arrive as the commands themselves.
	tdFill(m, "post", 100)
	m.DoS("TDIGEST.ADD", "pre", "5000", "-5000")
	m.DoS("TDIGEST.MERGE", "merged", "2", "pre", "post", "COMPRESSION", "500")
	m.DoS("TDIGEST.CREATE", "reset")
	m.DoS("TDIGEST.ADD", "reset", "1", "2")
	m.DoS("TDIGEST.RESET", "reset")
	waitDBSize(t, r, 4)
	// Queries merge buffers, so compare only once the replica has every
	// write: a query in between would change when it merges.
	if got := m.DoS("WAIT", "1", "10000"); got != ":1" {
		t.Fatalf("WAIT: %s", got)
	}
	want := map[string]string{}
	for _, k := range []string{"pre", "post", "merged", "reset"} {
		want[k] = tdState(m, k)
		if got := tdState(r, k); got != want[k] {
			t.Errorf("replica %s: %s, want %s", k, got, want[k])
		}
	}
	if got := r.DoS("TDIGEST.ADD", "post", "1"); !strings.HasPrefix(got, "-READONLY") {
		t.Fatalf("write on replica: %s", got)
	}
	if got := r.DoS("TDIGEST.MERGE", "post", "1", "pre"); !strings.HasPrefix(got, "-READONLY") {
		t.Fatalf("merge on replica: %s", got)
	}
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	// The replica's AOF (full-sync preamble plus the command stream) brings
	// back the same sketches.
	_, r = startAOFServer(t, dir)
	for k, w := range want {
		if got := tdState(r, k); got != w {
			t.Errorf("after AOF reload %s: %s, want %s", k, got, w)
		}
	}
}

func TestTDigest_NoKeyspaceEvents(t *testing.T) {
	_, mk := newSession(t)
	sub, w := mk(), mk()
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	expectReply(t, sub, `*["psubscribe", "__key*__:*", :1]`, "PSUBSCRIBE", "__key*__:*")
	// RedisBloom 8.4 emits no keyspace events of its own.
	expectReply(t, w, "+OK", "TDIGEST.CREATE", "t")
	expectReply(t, w, "+OK", "TDIGEST.ADD", "t", "1")
	expectReply(t, w, "+OK", "TDIGEST.MERGE", "m", "1", "t")
	expectReply(t, w, "+OK", "TDIGEST.RESET", "t")
	sessionNoPush(t, sub)
}

func TestTDigest_BGSaveCopyOnWrite(t *testing.T) {
	dir := t.TempDir()
	_, addr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	c := testutil.MustDial(t, addr)
	tdFill(c, "t", 1000)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := testutil.MustDial(t, addr)
		for i := range 300 {
			w.DoS("TDIGEST.ADD", "t", strconv.Itoa(i))
			if i%20 == 0 {
				w.DoS("TDIGEST.QUANTILE", "t", "0.5")
			}
		}
	}()
	for range 5 {
		c.DoS("BGSAVE")
		time.Sleep(5 * time.Millisecond)
	}
	<-done
	if got := c.DoS("TDIGEST.RANK", "t", "100000"); got != "*[:1300]" {
		t.Fatalf("rank = %s", got)
	}
}
