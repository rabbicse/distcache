// Command table registration and COMMAND introspection.

package server

import (
	"slices"
	"sort"
	"strings"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
)

// commandSpec is one command-table row; addCommand turns it into a *Command.
// The flag string and key positions drive locking and propagation, so they
// must match Redis exactly.
type commandSpec struct {
	name        string
	arity       int
	flags       string
	first, last int
	step        int
	group       string
	handler     Handler
	keys        KeysFunc
}

func (s *Server) registerCommands() {
	specs := []commandSpec{
		// strings
		{"get", 2, "readonly fast", 1, 1, 1, "string", cmdGet, nil},
		{"set", -3, "write denyoom", 1, 1, 1, "string", cmdSet, nil},
		{"setnx", 3, "write denyoom fast", 1, 1, 1, "string", cmdSetNX, nil},
		{"setex", 4, "write denyoom", 1, 1, 1, "string", cmdSetEX, nil},
		{"psetex", 4, "write denyoom", 1, 1, 1, "string", cmdPSetEX, nil},
		{"getset", 3, "write denyoom fast", 1, 1, 1, "string", cmdGetSet, nil},
		{"getdel", 2, "write fast", 1, 1, 1, "string", cmdGetDel, nil},
		{"getex", -2, "write fast", 1, 1, 1, "string", cmdGetEx, nil},
		{"mget", -2, "readonly fast", 1, -1, 1, "string", cmdMGet, nil},
		{"mset", -3, "write denyoom", 1, -1, 2, "string", cmdMSet, nil},
		{"msetex", -4, "write denyoom", 0, 0, 0, "string", cmdMSetEX, msetexKeys},
		{"digest", 2, "readonly fast", 1, 1, 1, "string", cmdDigest, nil},
		{"delex", -2, "write fast", 1, 1, 1, "string", cmdDelEx, nil},
		{"msetnx", -3, "write denyoom", 1, -1, 2, "string", cmdMSetNX, nil},
		{"strlen", 2, "readonly fast", 1, 1, 1, "string", cmdStrlen, nil},
		{"append", 3, "write denyoom fast", 1, 1, 1, "string", cmdAppend, nil},
		{"getrange", 4, "readonly", 1, 1, 1, "string", cmdGetRange, nil},
		{"substr", 4, "readonly", 1, 1, 1, "string", cmdGetRange, nil},
		{"setrange", 4, "write denyoom", 1, 1, 1, "string", cmdSetRange, nil},
		{"incr", 2, "write denyoom fast", 1, 1, 1, "string", cmdIncr, nil},
		{"decr", 2, "write denyoom fast", 1, 1, 1, "string", cmdDecr, nil},
		{"incrby", 3, "write denyoom fast", 1, 1, 1, "string", cmdIncrBy, nil},
		{"decrby", 3, "write denyoom fast", 1, 1, 1, "string", cmdDecrBy, nil},
		{"incrbyfloat", 3, "write denyoom fast", 1, 1, 1, "string", cmdIncrByFloat, nil},
		{"lcs", -3, "readonly", 1, 2, 1, "string", cmdLCS, nil},
		// bitmaps
		{"setbit", 4, "write denyoom", 1, 1, 1, "bitmap", cmdSetBit, nil},
		{"getbit", 3, "readonly fast", 1, 1, 1, "bitmap", cmdGetBit, nil},
		{"bitcount", -2, "readonly", 1, 1, 1, "bitmap", cmdBitCount, nil},
		{"bitpos", -3, "readonly", 1, 1, 1, "bitmap", cmdBitPos, nil},
		{"bitop", -4, "write denyoom", 2, -1, 1, "bitmap", cmdBitOp, nil},
		{"bitfield", -2, "write denyoom", 1, 1, 1, "bitmap", cmdBitField, nil},
		{"bitfield_ro", -2, "readonly fast", 1, 1, 1, "bitmap", cmdBitFieldRO, nil},
		// generic keyspace
		{"del", -2, "write", 1, -1, 1, "keyspace", cmdDel, nil},
		{"unlink", -2, "write fast", 1, -1, 1, "keyspace", cmdDel, nil},
		{"exists", -2, "readonly fast", 1, -1, 1, "keyspace", cmdExists, nil},
		{"touch", -2, "readonly fast", 1, -1, 1, "keyspace", cmdTouch, nil},
		{"type", 2, "readonly fast", 1, 1, 1, "keyspace", cmdType, nil},
		{"expire", -3, "write fast", 1, 1, 1, "keyspace", cmdExpire, nil},
		{"pexpire", -3, "write fast", 1, 1, 1, "keyspace", cmdPExpire, nil},
		{"expireat", -3, "write fast", 1, 1, 1, "keyspace", cmdExpireAt, nil},
		{"pexpireat", -3, "write fast", 1, 1, 1, "keyspace", cmdPExpireAt, nil},
		{"ttl", 2, "readonly fast", 1, 1, 1, "keyspace", cmdTTL, nil},
		{"pttl", 2, "readonly fast", 1, 1, 1, "keyspace", cmdPTTL, nil},
		{"expiretime", 2, "readonly fast", 1, 1, 1, "keyspace", cmdExpireTime, nil},
		{"pexpiretime", 2, "readonly fast", 1, 1, 1, "keyspace", cmdPExpireTime, nil},
		{"persist", 2, "write fast", 1, 1, 1, "keyspace", cmdPersist, nil},
		{"keys", 2, "readonly global", 0, 0, 0, "keyspace", cmdKeys, nil},
		{"scan", -2, "readonly global", 0, 0, 0, "keyspace", cmdScan, nil},
		{"randomkey", 1, "readonly global", 0, 0, 0, "keyspace", cmdRandomKey, nil},
		{"rename", 3, "write", 1, 2, 1, "keyspace", cmdRename, nil},
		{"renamenx", 3, "write fast", 1, 2, 1, "keyspace", cmdRenameNX, nil},
		{"move", 3, "write fast", 1, 1, 1, "keyspace", cmdMove, nil},
		{"copy", -3, "write denyoom", 1, 2, 1, "keyspace", cmdCopy, nil},
		{"object", -2, "readonly", 2, 2, 1, "keyspace", cmdObject, nil},
		{"dump", 2, "readonly", 1, 1, 1, "keyspace", cmdDump, nil},
		{"restore", -4, "write denyoom", 1, 1, 1, "keyspace", cmdRestore, nil},
		{"migrate", -6, "write nocombine", 3, 3, 1, "keyspace", cmdMigrate, migrateKeys},
		{"sort", -2, "write denyoom", 1, 1, 1, "keyspace", cmdSort, sortKeys},
		{"sort_ro", -2, "readonly", 1, 1, 1, "keyspace", cmdSortRO, sortKeys},
		{"dbsize", 1, "readonly fast", 0, 0, 0, "keyspace", cmdDBSize, nil},
		{"flushdb", -1, "write lockall", 0, 0, 0, "keyspace", cmdFlushDB, nil},
		{"flushall", -1, "write lockall", 0, 0, 0, "keyspace", cmdFlushAll, nil},
		{"swapdb", 3, "write fast lockall", 0, 0, 0, "keyspace", cmdSwapDB, nil},
		{"select", 2, "loading stale fast", 0, 0, 0, "connection", cmdSelect, nil},
		// lists
		{"lpush", -3, "write denyoom fast", 1, 1, 1, "list", cmdLPush, nil},
		{"rpush", -3, "write denyoom fast", 1, 1, 1, "list", cmdRPush, nil},
		{"lpushx", -3, "write denyoom fast", 1, 1, 1, "list", cmdLPushX, nil},
		{"rpushx", -3, "write denyoom fast", 1, 1, 1, "list", cmdRPushX, nil},
		{"lpop", -2, "write fast", 1, 1, 1, "list", cmdLPop, nil},
		{"rpop", -2, "write fast", 1, 1, 1, "list", cmdRPop, nil},
		{"llen", 2, "readonly fast", 1, 1, 1, "list", cmdLLen, nil},
		{"lindex", 3, "readonly", 1, 1, 1, "list", cmdLIndex, nil},
		{"lset", 4, "write denyoom", 1, 1, 1, "list", cmdLSet, nil},
		{"lrange", 4, "readonly", 1, 1, 1, "list", cmdLRange, nil},
		{"ltrim", 4, "write", 1, 1, 1, "list", cmdLTrim, nil},
		{"lrem", 4, "write", 1, 1, 1, "list", cmdLRem, nil},
		{"linsert", 5, "write denyoom", 1, 1, 1, "list", cmdLInsert, nil},
		{"lpos", -3, "readonly", 1, 1, 1, "list", cmdLPos, nil},
		{"lmove", 5, "write denyoom", 1, 2, 1, "list", cmdLMove, nil},
		{"rpoplpush", 3, "write denyoom", 1, 2, 1, "list", cmdRPopLPush, nil},
		{"blmove", 6, "write denyoom blocking", 1, 2, 1, "list", cmdBLMove, nil},
		{"brpoplpush", 4, "write denyoom blocking", 1, 2, 1, "list", cmdBRPopLPush, nil},
		{"blpop", -3, "write blocking", 1, -2, 1, "list", cmdBLPop, nil},
		{"brpop", -3, "write blocking", 1, -2, 1, "list", cmdBRPop, nil},
		{"lmpop", -4, "write", 0, 0, 0, "list", cmdLMPop, numKeysAt(1)},
		{"blmpop", -5, "write blocking", 0, 0, 0, "list", cmdBLMPop, numKeysAt(2)},
		// hashes
		{"hset", -4, "write denyoom fast", 1, 1, 1, "hash", cmdHSet, nil},
		{"hmset", -4, "write denyoom fast", 1, 1, 1, "hash", cmdHSet, nil},
		{"hsetnx", 4, "write denyoom fast", 1, 1, 1, "hash", cmdHSetNX, nil},
		{"hget", 3, "readonly fast", 1, 1, 1, "hash", cmdHGet, nil},
		{"hmget", -3, "readonly fast", 1, 1, 1, "hash", cmdHMGet, nil},
		{"hdel", -3, "write fast", 1, 1, 1, "hash", cmdHDel, nil},
		{"hlen", 2, "readonly fast", 1, 1, 1, "hash", cmdHLen, nil},
		{"hstrlen", 3, "readonly fast", 1, 1, 1, "hash", cmdHStrlen, nil},
		{"hexists", 3, "readonly fast", 1, 1, 1, "hash", cmdHExists, nil},
		{"hgetall", 2, "readonly", 1, 1, 1, "hash", cmdHGetAll, nil},
		{"hkeys", 2, "readonly", 1, 1, 1, "hash", cmdHKeys, nil},
		{"hvals", 2, "readonly", 1, 1, 1, "hash", cmdHVals, nil},
		{"hincrby", 4, "write denyoom fast", 1, 1, 1, "hash", cmdHIncrBy, nil},
		{"hincrbyfloat", 4, "write denyoom fast", 1, 1, 1, "hash", cmdHIncrByFloat, nil},
		{"hrandfield", -2, "readonly", 1, 1, 1, "hash", cmdHRandField, nil},
		{"hscan", -3, "readonly", 1, 1, 1, "hash", cmdHScan, nil},
		{"hexpire", -6, "write denyoom fast", 1, 1, 1, "hash", cmdHExpire, nil},
		{"hpexpire", -6, "write denyoom fast", 1, 1, 1, "hash", cmdHPExpire, nil},
		{"hexpireat", -6, "write denyoom fast", 1, 1, 1, "hash", cmdHExpireAt, nil},
		{"hpexpireat", -6, "write denyoom fast", 1, 1, 1, "hash", cmdHPExpireAt, nil},
		{"httl", -5, "readonly fast", 1, 1, 1, "hash", cmdHTTL, nil},
		{"hpttl", -5, "readonly fast", 1, 1, 1, "hash", cmdHPTTL, nil},
		{"hexpiretime", -5, "readonly fast", 1, 1, 1, "hash", cmdHExpireTime, nil},
		{"hpexpiretime", -5, "readonly fast", 1, 1, 1, "hash", cmdHPExpireTime, nil},
		{"hpersist", -5, "write fast", 1, 1, 1, "hash", cmdHPersist, nil},
		{"hgetdel", -5, "write fast", 1, 1, 1, "hash", cmdHGetDel, nil},
		{"hgetex", -5, "write denyoom fast", 1, 1, 1, "hash", cmdHGetEx, nil},
		{"hsetex", -6, "write denyoom fast", 1, 1, 1, "hash", cmdHSetEx, nil},
		// sets
		{"sadd", -3, "write denyoom fast", 1, 1, 1, "set", cmdSAdd, nil},
		{"srem", -3, "write fast", 1, 1, 1, "set", cmdSRem, nil},
		{"scard", 2, "readonly fast", 1, 1, 1, "set", cmdSCard, nil},
		{"sismember", 3, "readonly fast", 1, 1, 1, "set", cmdSIsMember, nil},
		{"smismember", -3, "readonly fast", 1, 1, 1, "set", cmdSMIsMember, nil},
		{"smembers", 2, "readonly", 1, 1, 1, "set", cmdSMembers, nil},
		{"srandmember", -2, "readonly", 1, 1, 1, "set", cmdSRandMember, nil},
		{"spop", -2, "write fast", 1, 1, 1, "set", cmdSPop, nil},
		{"smove", 4, "write fast", 1, 2, 1, "set", cmdSMove, nil},
		{"sinter", -2, "readonly", 1, -1, 1, "set", cmdSInter, nil},
		{"sunion", -2, "readonly", 1, -1, 1, "set", cmdSUnion, nil},
		{"sdiff", -2, "readonly", 1, -1, 1, "set", cmdSDiff, nil},
		{"sinterstore", -3, "write denyoom", 1, -1, 1, "set", cmdSInterStore, nil},
		{"sunionstore", -3, "write denyoom", 1, -1, 1, "set", cmdSUnionStore, nil},
		{"sdiffstore", -3, "write denyoom", 1, -1, 1, "set", cmdSDiffStore, nil},
		{"sintercard", -3, "readonly", 0, 0, 0, "set", cmdSInterCard, numKeysAt(1)},
		{"sscan", -3, "readonly", 1, 1, 1, "set", cmdSScan, nil},
		// sorted sets
		{"zadd", -4, "write denyoom fast", 1, 1, 1, "sortedset", cmdZAdd, nil},
		{"zincrby", 4, "write denyoom fast", 1, 1, 1, "sortedset", cmdZIncrBy, nil},
		{"zrem", -3, "write fast", 1, 1, 1, "sortedset", cmdZRem, nil},
		{"zcard", 2, "readonly fast", 1, 1, 1, "sortedset", cmdZCard, nil},
		{"zscore", 3, "readonly fast", 1, 1, 1, "sortedset", cmdZScore, nil},
		{"zmscore", -3, "readonly fast", 1, 1, 1, "sortedset", cmdZMScore, nil},
		{"zrank", -3, "readonly fast", 1, 1, 1, "sortedset", cmdZRank, nil},
		{"zrevrank", -3, "readonly fast", 1, 1, 1, "sortedset", cmdZRevRank, nil},
		{"zcount", 4, "readonly fast", 1, 1, 1, "sortedset", cmdZCount, nil},
		{"zlexcount", 4, "readonly fast", 1, 1, 1, "sortedset", cmdZLexCount, nil},
		{"zrange", -4, "readonly", 1, 1, 1, "sortedset", cmdZRange, nil},
		{"zrevrange", -4, "readonly", 1, 1, 1, "sortedset", cmdZRevRange, nil},
		{"zrangebyscore", -4, "readonly", 1, 1, 1, "sortedset", cmdZRangeByScore, nil},
		{"zrevrangebyscore", -4, "readonly", 1, 1, 1, "sortedset", cmdZRevRangeByScore, nil},
		{"zrangebylex", -4, "readonly", 1, 1, 1, "sortedset", cmdZRangeByLex, nil},
		{"zrevrangebylex", -4, "readonly", 1, 1, 1, "sortedset", cmdZRevRangeByLex, nil},
		{"zrangestore", -5, "write denyoom", 1, 2, 1, "sortedset", cmdZRangeStore, nil},
		{"zremrangebyrank", 4, "write", 1, 1, 1, "sortedset", cmdZRemRangeByRank, nil},
		{"zremrangebyscore", 4, "write", 1, 1, 1, "sortedset", cmdZRemRangeByScore, nil},
		{"zremrangebylex", 4, "write", 1, 1, 1, "sortedset", cmdZRemRangeByLex, nil},
		{"zpopmin", -2, "write fast", 1, 1, 1, "sortedset", cmdZPopMin, nil},
		{"zpopmax", -2, "write fast", 1, 1, 1, "sortedset", cmdZPopMax, nil},
		{"bzpopmin", -3, "write fast blocking", 1, -2, 1, "sortedset", cmdBZPopMin, nil},
		{"bzpopmax", -3, "write fast blocking", 1, -2, 1, "sortedset", cmdBZPopMax, nil},
		{"zmpop", -4, "write", 0, 0, 0, "sortedset", cmdZMPop, numKeysAt(1)},
		{"bzmpop", -5, "write blocking", 0, 0, 0, "sortedset", cmdBZMPop, numKeysAt(2)},
		{"zrandmember", -2, "readonly", 1, 1, 1, "sortedset", cmdZRandMember, nil},
		{"zunion", -3, "readonly", 0, 0, 0, "sortedset", cmdZUnion, numKeysAt(1)},
		{"zinter", -3, "readonly", 0, 0, 0, "sortedset", cmdZInter, numKeysAt(1)},
		{"zdiff", -3, "readonly", 0, 0, 0, "sortedset", cmdZDiff, numKeysAt(1)},
		{"zunionstore", -4, "write denyoom", 0, 0, 0, "sortedset", cmdZUnionStore, zstoreKeys},
		{"zinterstore", -4, "write denyoom", 0, 0, 0, "sortedset", cmdZInterStore, zstoreKeys},
		{"zdiffstore", -4, "write denyoom", 0, 0, 0, "sortedset", cmdZDiffStore, zstoreKeys},
		{"zintercard", -3, "readonly", 0, 0, 0, "sortedset", cmdZInterCard, numKeysAt(1)},
		{"zscan", -3, "readonly", 1, 1, 1, "sortedset", cmdZScan, nil},
		// streams
		{"xadd", -5, "write denyoom fast", 1, 1, 1, "stream", cmdXAdd, nil},
		{"xlen", 2, "readonly fast", 1, 1, 1, "stream", cmdXLen, nil},
		{"xrange", -4, "readonly", 1, 1, 1, "stream", cmdXRange, nil},
		{"xrevrange", -4, "readonly", 1, 1, 1, "stream", cmdXRevRange, nil},
		{"xdel", -3, "write fast", 1, 1, 1, "stream", cmdXDel, nil},
		{"xdelex", -5, "write fast", 1, 1, 1, "stream", cmdXDelEx, nil},
		{"xtrim", -4, "write", 1, 1, 1, "stream", cmdXTrim, nil},
		{"xsetid", -3, "write denyoom fast", 1, 1, 1, "stream", cmdXSetID, nil},
		{"xread", -4, "readonly blocking", 0, 0, 0, "stream", cmdXRead, xreadKeys},
		{"xreadgroup", -7, "write blocking", 0, 0, 0, "stream", cmdXReadGroup, xreadKeys},
		{"xgroup", -2, "write denyoom", 2, 2, 1, "stream", cmdXGroup, nil},
		{"xack", -4, "write fast", 1, 1, 1, "stream", cmdXAck, nil},
		{"xackdel", -6, "write fast", 1, 1, 1, "stream", cmdXAckDel, nil},
		{"xpending", -3, "readonly", 1, 1, 1, "stream", cmdXPending, nil},
		{"xclaim", -6, "write fast", 1, 1, 1, "stream", cmdXClaim, nil},
		{"xautoclaim", -6, "write fast", 1, 1, 1, "stream", cmdXAutoClaim, nil},
		{"xinfo", -2, "readonly", 2, 2, 1, "stream", cmdXInfo, nil},
		// hyperloglog
		{"pfadd", -2, "write denyoom fast", 1, 1, 1, "hyperloglog", cmdPFAdd, nil},
		{"pfcount", -2, "readonly may_replicate exclusive", 1, -1, 1, "hyperloglog", cmdPFCount, nil},
		{"pfmerge", -2, "write denyoom", 1, -1, 1, "hyperloglog", cmdPFMerge, nil},
		{"pfdebug", 3, "write denyoom admin", 2, 2, 1, "hyperloglog", cmdPFDebug, nil},
		{"pfselftest", 1, "admin", 0, 0, 0, "hyperloglog", cmdPFSelfTest, nil},
		// geo
		{"geoadd", -5, "write denyoom", 1, 1, 1, "geo", cmdGeoAdd, nil},
		{"geopos", -2, "readonly", 1, 1, 1, "geo", cmdGeoPos, nil},
		{"geodist", -4, "readonly", 1, 1, 1, "geo", cmdGeoDist, nil},
		{"geohash", -2, "readonly", 1, 1, 1, "geo", cmdGeoHash, nil},
		{"georadius", -6, "write denyoom", 1, 1, 1, "geo", cmdGeoRadius, georadiusKeys},
		{"georadius_ro", -6, "readonly", 1, 1, 1, "geo", cmdGeoRadiusRO, nil},
		{"georadiusbymember", -5, "write denyoom", 1, 1, 1, "geo", cmdGeoRadiusByMember, georadiusKeys},
		{"georadiusbymember_ro", -5, "readonly", 1, 1, 1, "geo", cmdGeoRadiusByMemberRO, nil},
		{"geosearch", -7, "readonly", 1, 1, 1, "geo", cmdGeoSearch, nil},
		{"geosearchstore", -8, "write denyoom", 1, 2, 1, "geo", cmdGeoSearchStore, nil},
		// pub/sub
		{"subscribe", -2, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdSubscribe, nil},
		{"unsubscribe", -1, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdUnsubscribe, nil},
		{"psubscribe", -2, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdPSubscribe, nil},
		{"punsubscribe", -1, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdPUnsubscribe, nil},
		{"ssubscribe", -2, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdSSubscribe, nil},
		{"sunsubscribe", -1, "pubsub noscript loading stale", 0, 0, 0, "pubsub", cmdSUnsubscribe, nil},
		{"publish", 3, "pubsub loading stale fast may_replicate", 0, 0, 0, "pubsub", cmdPublish, nil},
		{"spublish", 3, "pubsub loading stale fast may_replicate", 0, 0, 0, "pubsub", cmdSPublish, nil},
		{"pubsub", -2, "pubsub loading stale", 0, 0, 0, "pubsub", cmdPubsub, nil},
		// transactions
		{"multi", 1, "noscript loading stale fast allow_busy txctl", 0, 0, 0, "transaction", cmdMulti, nil},
		{"exec", 1, "noscript loading stale skip_slowlog txctl", 0, 0, 0, "transaction", cmdExec, nil},
		{"discard", 1, "noscript loading stale fast allow_busy txctl", 0, 0, 0, "transaction", cmdDiscard, nil},
		{"watch", -2, "noscript loading stale fast allow_busy txctl", 1, -1, 1, "transaction", cmdWatch, nil},
		{"unwatch", 1, "noscript loading stale fast allow_busy txctl", 0, 0, 0, "transaction", cmdUnwatch, nil},
		// scripting
		// nocombine: a script that runs on its declared keys' shards
		// (scripting_keys.go) must not run on a shard's combiner.
		{"eval", -3, "noscript skip_monitor may_replicate lockall exclusive nocombine", 0, 0, 0, "scripting", cmdEval, numKeysAt(2)},
		{"evalsha", -3, "noscript skip_monitor may_replicate lockall exclusive nocombine", 0, 0, 0, "scripting", cmdEvalSha, numKeysAt(2)},
		{"eval_ro", -3, "noscript skip_monitor readonly lockall", 0, 0, 0, "scripting", cmdEvalRO, numKeysAt(2)},
		{"evalsha_ro", -3, "noscript skip_monitor readonly lockall", 0, 0, 0, "scripting", cmdEvalShaRO, numKeysAt(2)},
		{"script", -2, "noscript allow_busy", 0, 0, 0, "scripting", cmdScript, nil},
		{"fcall", -3, "noscript skip_monitor may_replicate lockall exclusive", 0, 0, 0, "scripting", cmdFCall, numKeysAt(2)},
		{"fcall_ro", -3, "noscript skip_monitor readonly lockall", 0, 0, 0, "scripting", cmdFCallRO, numKeysAt(2)},
		{"function", -2, "noscript may_replicate allow_busy", 0, 0, 0, "scripting", cmdFunction, nil},
		// connection
		{"ping", -1, "fast loading stale", 0, 0, 0, "connection", cmdPing, nil},
		{"echo", 2, "fast loading stale", 0, 0, 0, "connection", cmdEcho, nil},
		{"quit", -1, "noscript loading stale fast no_auth allow_busy txctl", 0, 0, 0, "connection", cmdQuit, nil},
		{"reset", 1, "noscript loading stale fast no_auth allow_busy txctl", 0, 0, 0, "connection", cmdReset, nil},
		{"hello", -1, "noscript loading stale fast no_auth allow_busy", 0, 0, 0, "connection", cmdHello, nil},
		{"auth", -2, "noscript loading stale fast no_auth allow_busy", 0, 0, 0, "connection", cmdAuth, nil},
		{"client", -2, "noscript loading stale", 0, 0, 0, "connection", cmdClient, nil},
		// server
		{"command", -1, "loading stale", 0, 0, 0, "server", cmdCommand, nil},
		{"config", -2, "admin noscript loading stale", 0, 0, 0, "server", cmdConfig, nil},
		{"info", -1, "loading stale", 0, 0, 0, "server", cmdInfo, nil},
		{"debug", -2, "admin noscript loading stale no_multi", 0, 0, 0, "server", cmdDebug, nil},
		{"time", 1, "loading stale fast", 0, 0, 0, "server", cmdTime, nil},
		{"lastsave", 1, "loading stale fast", 0, 0, 0, "server", cmdLastSave, nil},
		{"save", 1, "admin noscript", 0, 0, 0, "server", cmdSave, nil},
		{"bgsave", -1, "admin noscript", 0, 0, 0, "server", cmdBgSave, nil},
		{"bgrewriteaof", 1, "admin noscript", 0, 0, 0, "server", cmdBgRewriteAOF, nil},
		{"shutdown", -1, "admin noscript loading stale", 0, 0, 0, "server", cmdShutdown, nil},
		{"monitor", 1, "admin noscript loading stale", 0, 0, 0, "server", cmdMonitor, nil},
		{"memory", -2, "readonly", 0, 0, 0, "server", cmdMemory, nil},
		{"latency", -2, "admin noscript loading stale", 0, 0, 0, "server", cmdLatency, nil},
		{"lolwut", -1, "readonly fast", 0, 0, 0, "server", cmdLolwut, nil},
		{"module", -2, "admin noscript", 0, 0, 0, "server", cmdModule, nil},
		{"acl", -2, "noscript loading stale", 0, 0, 0, "server", cmdACL, nil},
		{"slowlog", -2, "admin loading stale", 0, 0, 0, "server", cmdSlowlog, nil},
		{"role", 1, "noscript loading stale fast", 0, 0, 0, "server", cmdRole, nil},
		{"failover", -1, "admin noscript stale", 0, 0, 0, "server", cmdFailover, nil},
		{"replicaof", 3, "admin noscript stale", 0, 0, 0, "server", cmdReplicaOf, nil},
		{"slaveof", 3, "admin noscript stale", 0, 0, 0, "server", cmdReplicaOf, nil},
		{"sync", 1, "admin noscript", 0, 0, 0, "server", cmdSync, nil},
		{"psync", -3, "admin noscript", 0, 0, 0, "server", cmdSync, nil},
		{"replconf", -1, "admin noscript loading stale allow_busy", 0, 0, 0, "server", cmdReplconf, nil},
		{"wait", 3, "noscript", 0, 0, 0, "server", cmdWait, nil},
		{"waitaof", 4, "noscript", 0, 0, 0, "server", cmdWaitAOF, nil},
		{"cluster", -2, "", 0, 0, 0, "server", cmdCluster, nil},
		{"readonly", 1, "fast loading stale", 0, 0, 0, "connection", cmdReadonly, nil},
		{"readwrite", 1, "fast loading stale", 0, 0, 0, "connection", cmdReadwrite, nil},
		{"asking", 1, "fast", 0, 0, 0, "connection", cmdAsking, nil},
		{"restore-asking", -4, "write denyoom asking", 1, 1, 1, "server", cmdRestore, nil},
		{"trimslots", -5, "write", 0, 0, 0, "server", cmdTrimSlots, nil},
	}
	notifyClass := map[string]int64{
		"string": config.NotifyString, "bitmap": config.NotifyString, "keyspace": config.NotifyGeneric,
		"list": config.NotifyList, "hash": config.NotifyHash, "set": config.NotifySet,
		"sortedset": config.NotifyZSet, "stream": config.NotifyStream, "hyperloglog": config.NotifyString,
		"geo": config.NotifyZSet,
	}
	renamed := s.cfg.Renamed()
	s.commands = make(map[string]*Command, len(specs))
	for _, sp := range specs {
		s.addCommand(sp, renamed, notifyClass)
	}
	s.addModuleCommands(renamed)
	s.commands["config"].Subs = []string{"get", "set", "resetstat", "rewrite", "help"}
	s.commands["client"].Subs = []string{"id", "getname", "setname", "setinfo", "info", "list", "kill", "pause", "unpause", "reply", "no-evict", "no-touch", "unblock", "caching", "getredir", "tracking", "trackinginfo", "help"}
	s.commands["object"].Subs = []string{"encoding", "freq", "idletime", "refcount", "help"}
	s.commands["xgroup"].Subs = []string{"create", "setid", "destroy", "createconsumer", "delconsumer", "help"}
	s.commands["xinfo"].Subs = []string{"stream", "groups", "consumers", "help"}
	s.commands["script"].Subs = []string{"load", "exists", "flush", "kill", "debug", "help"}
	s.commands["function"].Subs = []string{"load", "list", "delete", "flush", "dump", "restore", "stats", "kill", "help"}
	s.commands["acl"].Subs = []string{"cat", "deluser", "dryrun", "genpass", "getuser", "help", "list", "load", "log", "save", "setuser", "users", "whoami"}
	for _, name := range transientArgCommands {
		s.commands[name].transientArgs = true
	}
	for _, name := range batchableCommands {
		s.commands[name].batch = true
	}
	for _, cmd := range s.commands {
		switch cmd.Name {
		case "spublish", "ssubscribe", "sunsubscribe":
			cmd.shardChannels = true
		}
	}
	s.buildACL(specs)
	s.hot.initCommands(s.commands)
	markLoopHandOff(s.commands)
}

// lockKeysFor returns the LockKeys of commands that read a key named only
// through a subcommand, keyed by the original (not renamed) command name.
func lockKeysFor(name string) KeysFunc {
	switch name {
	case "memory":
		return subcommandKey("usage")
	case "debug":
		return subcommandKey("object")
	}
	return nil
}

// subcommandKey returns a KeysFunc for commands like MEMORY USAGE key, whose
// key is the argument after one of the given subcommands.
func subcommandKey(subs ...string) KeysFunc {
	return func(args [][]byte) ([]int, bool) {
		if len(args) > 2 && slices.ContainsFunc(subs, func(sub string) bool { return strings.EqualFold(string(args[1]), sub) }) {
			return []int{2}, false
		}
		return nil, false
	}
}

// addCommand builds a Command from sp and adds it to the command table,
// honouring rename-command (an empty new name disables the command). It is
// not safe for concurrent use: call it only while no client is executing.
func (s *Server) addCommand(sp commandSpec, renamed map[string]string, notifyClass map[string]int64) {
	cmd := &Command{
		Name: sp.name, Arity: sp.arity, Flags: parseFlags(sp.flags), First: sp.first, Last: sp.last,
		Step: sp.step, Group: sp.group, Handler: sp.handler, Keys: sp.keys, LockKeys: lockKeysFor(sp.name),
	}
	if cmd.Has(FlagWrite) {
		cmd.NotifyClass = notifyClass[sp.group]
		cmd.Event = sp.name
		switch sp.name {
		case "delex":
			// DELEX notifies like DEL, in the generic class.
			cmd.NotifyClass, cmd.Event = config.NotifyGeneric, "del"
		case "msetex":
			// MSETEX emits "set" then "expire" per key itself, in key order.
			cmd.NotifyClass = 0
		case "xdelex":
			// Redis fires "xdel" for XDELEX, once it deleted something.
			cmd.Event = "xdel"
		case "xackdel":
			// An acknowledgement alone fires nothing, so cmdXAckDel
			// fires "xdel" itself when it deleted entries.
			cmd.NotifyClass = 0
		case "xadd":
			// cmdXAdd fires "xadd" and then, when it trimmed, "xtrim",
			// in Redis's order; the dispatcher's single event would come
			// after anything the handler fires.
			cmd.NotifyClass = 0
		case "migrate":
			cmd.Event = "del" // the keys it moves away are deleted here
		case "restore-asking":
			// Redis's group is "server", but restoreCommand fires
			// "restore" in the generic class, as for RESTORE.
			cmd.NotifyClass, cmd.Event = config.NotifyGeneric, "restore"
		}
	}
	switch sp.name {
	case "eval", "eval_ro":
		cmd.evalScript = evalByBody
	case "evalsha", "evalsha_ro":
		cmd.evalScript = evalBySha
	}
	switch sp.name {
	case "eval_ro", "evalsha_ro", "fcall_ro":
		cmd.noTrack = true
	case "sinterstore", "sunionstore", "sdiffstore", "zunionstore", "zinterstore", "zdiffstore",
		"zrangestore", "geosearchstore", "pfmerge", "bitop":
		cmd.trackWrites = trackWritesFirst
	case "copy", "sort", "georadius", "georadiusbymember":
		cmd.trackWrites = trackWritesLast
	}
	if s.acl != nil {
		// A command added after startup (tests only): give it an ACL view.
		// Users created earlier allow it only through allcommands.
		if cmd.acl = s.acl.table.Lookup(sp.name); cmd.acl == nil {
			def, fallback := aclDef(sp)
			cmd.acl = s.acl.table.Add(sp.name, def, fallback)
		}
	}
	name := sp.name
	if nn, ok := renamed[name]; ok {
		if nn == "" {
			return
		}
		name = strings.ToLower(nn)
	}
	s.commands[name] = cmd
}

var flagWire = []struct {
	f    Flag
	name string
}{
	{FlagWrite, "write"}, {FlagReadonly, "readonly"}, {FlagDenyOOM, "denyoom"}, {FlagModule, "module"}, {FlagAdmin, "admin"},
	{FlagPubSub, "pubsub"}, {FlagNoScript, "noscript"}, {FlagBlocking, "blocking"}, {FlagLoading, "loading"},
	{FlagStale, "stale"}, {FlagSkipMonitor, "skip_monitor"}, {FlagSkipSlowlog, "skip_slowlog"}, {FlagAsking, "asking"},
	{FlagFast, "fast"}, {FlagNoAuth, "no_auth"}, {FlagMayReplicate, "may_replicate"}, {FlagAllowBusy, "allow_busy"},
}

func cmdCommand(c *Ctx) {
	s := c.server
	if len(c.Args) == 1 {
		names := s.sortedCommandNames()
		c.W.WriteArrayLen(len(names))
		for _, n := range names {
			c.writeCommandInfo(s.commands[n])
		}
		return
	}
	switch strings.ToLower(c.Arg(1)) {
	case "count":
		c.W.WriteInt(int64(len(s.commands)))
	case "info":
		names := argStrings(c.Args[2:])
		if len(names) == 0 {
			names = s.sortedCommandNames()
		}
		c.W.WriteArrayLen(len(names))
		for _, n := range names {
			if cmd := s.commands[strings.ToLower(n)]; cmd != nil {
				c.writeCommandInfo(cmd)
			} else if cmd, sub, ok := s.lookupSubcommand(n); ok {
				c.writeSubcommandInfo(cmd, sub, redisCommandMeta[cmd.Name])
			} else {
				c.W.WriteNull() // addReplyNull: $-1 in RESP2
			}
		}
	case "docs":
		names := argStrings(c.Args[2:])
		if len(names) == 0 {
			names = s.sortedCommandNames()
		}
		type docEntry struct {
			name string
			cmd  *Command
			sub  string
		}
		var found []docEntry
		for _, n := range names {
			if cmd := s.commands[strings.ToLower(n)]; cmd != nil {
				found = append(found, docEntry{cmd.Name, cmd, ""})
			} else if cmd, sub, ok := s.lookupSubcommand(n); ok {
				found = append(found, docEntry{cmd.Name + "|" + sub, cmd, sub})
			}
		}
		c.W.WriteMapLen(len(found))
		for _, e := range found {
			c.W.WriteBulkString(e.name)
			c.writeCommandDocs(e.cmd, e.sub)
		}
	case "list":
		names := s.sortedCommandNames()
		if len(c.Args) == 5 && c.Is(2, "filterby") {
			// As Redis's commandListWithFilter: each command, then its
			// subcommands by full name ("config|get"); ACLCAT takes a
			// category name without "@" and an unknown one lists nothing;
			// MODULE matches the module name case-insensitively.
			var match func(full string, cmd *Command, ac *acl.Command) bool
			val := strings.ToLower(c.Arg(4))
			switch strings.ToLower(c.Arg(3)) {
			case "aclcat":
				bit := acl.CategoryByName(val)
				match = func(_ string, _ *Command, ac *acl.Command) bool {
					return bit != 0 && ac != nil && ac.Categories&bit != 0
				}
			case "pattern":
				match = func(full string, _ *Command, _ *acl.Command) bool { return matchGlob(val, full) }
			case "module":
				match = func(_ string, cmd *Command, _ *acl.Command) bool {
					return cmd.Module != "" && strings.EqualFold(cmd.Module, val)
				}
			default:
				c.SyntaxErr()
				return
			}
			var out []string
			for _, n := range names {
				cmd := s.commands[n]
				if match(n, cmd, cmd.acl) {
					out = append(out, n)
				}
				for _, sub := range slices.Sorted(slices.Values(cmd.Subs)) {
					var ac *acl.Command
					if cmd.acl != nil {
						ac = cmd.acl.Subs[sub]
					}
					if full := n + "|" + sub; match(full, cmd, ac) {
						out = append(out, full)
					}
				}
			}
			names = out
		} else if len(c.Args) != 2 {
			c.SyntaxErr()
			return
		}
		c.W.WriteStrings(names)
	case "getkeys", "getkeysandflags":
		if len(c.Args) < 3 {
			c.WrongSubArgs()
			return
		}
		cmd := s.commands[strings.ToLower(c.Arg(2))]
		if cmd == nil {
			c.Err("ERR Invalid command specified")
			return
		}
		args := c.Args[2:]
		if (cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) {
			c.Err("ERR Invalid number of arguments specified for command")
			return
		}
		pos, _ := cmd.KeyPositions(args)
		// MSETEX locks the keys it can find even when numkeys promises more
		// than there are; Redis rejects such arguments here.
		if cmd.Name == "msetex" && !msetexCountFits(args) {
			c.Err("ERR Invalid arguments specified for command")
			return
		}
		if len(pos) == 0 {
			// A module command with movable keys finds none in bad
			// arguments, which Redis words differently from having no keys.
			if cmd.Module != "" && cmd.Keys != nil {
				c.Err("ERR Invalid arguments specified for command")
				return
			}
			c.Err("ERR The command has no key arguments")
			return
		}
		withFlags := strings.EqualFold(c.Arg(1), "getkeysandflags")
		var flags map[int]uint16
		if withFlags && cmd.acl != nil {
			flags = cmd.acl.KeyFlags(args)
		}
		c.W.WriteArrayLen(len(pos))
		for _, p := range pos {
			if !withFlags {
				c.W.WriteBulk(args[p])
				continue
			}
			c.W.WriteArrayLen(2)
			c.W.WriteBulk(args[p])
			names := keyFlagNames(flags[p])
			if len(names) == 0 {
				// No key spec names this position.
				if cmd.Has(FlagWrite) {
					names = []string{"RW"}
				} else {
					names = []string{"RO"}
				}
			}
			c.W.WriteSetLen(len(names))
			for _, n := range names {
				c.W.WriteSimple(n)
			}
		}
	case "help":
		c.writeHelp("COMMAND", []string{
			"(no subcommand)", "    Return details about all commands.",
			"COUNT", "    Return the total number of commands in this server.",
			"LIST", "    Return a list of all commands in this server.",
			"INFO [<command-name> ...]", "    Return details about multiple commands.",
			"DOCS [<command-name> ...]", "    Return documentation details about multiple commands.",
			"GETKEYS <full-command>", "    Return the keys from a full command.",
			"GETKEYSANDFLAGS <full-command>", "    Return the keys and the access flags from a full command.",
		})
	default:
		c.UnknownSub()
	}
}

func (s *Server) sortedCommandNames() []string {
	names := make([]string, 0, len(s.commands))
	for n := range s.commands {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// transientArgCommands may have their argument memory reused (see
// resp.Reader.Recycle). A command belongs here only if nothing keeps its
// argument slice or any argument's bytes after it ran: they are reads that
// cannot block, whose handlers copy the keys into strings and reply with
// stored data or numbers, and PING and ECHO, whose replies copy their
// argument into the reply buffer. Everything that sees every command copies
// what it keeps (SLOWLOG, MONITOR, client-side caching), and a command queued
// by MULTI never gets as far as call.
var transientArgCommands = []string{"get", "strlen", "exists", "type", "ttl", "pttl", "ping", "echo"}
