// Keys of module commands whose positions First, Last and Step cannot
// describe, and the key permission check of commands that find their keys
// themselves.
//
// The positions decide which shards are locked, which keys the ACL check
// covers and what COMMAND GETKEYS answers, so all three come from one place:
//
//   - A fixed pattern needs no function, even a trailing non-key argument:
//     JSON.MGET key [key ...] path is First 1, Last -2, Step 1, and TS.MADD
//     key timestamp value [...] is First 1, Last -1, Step 3.
//   - A key count among the arguments (CMS.MERGE, TDIGEST.MERGE) needs
//     moduleCommand.Keys, usually keysNumKeys. Set First, Last and Step too:
//     they are what COMMAND INFO shows beside the movablekeys flag.
//   - A command that selects keys by their content (TS.MRANGE's label
//     filter) or names none (FT.AGGREGATE's index is not a key) declares no
//     key. If it reads keys it has the "global" flag and walks the shards
//     with Ctx.forEachShard or Ctx.withShard. The ACL check before the
//     handler covers none of those keys, so the handler asks
//     Ctx.keyReadable. What it does on false is the module's rule:
//     RedisTimeSeries 8.4's TS.MGET, TS.MRANGE and TS.MREVRANGE do not skip
//     the key, they fail the whole command with "NOPERM TSDB: current user
//     doesn't have read permission to one or more keys that match the
//     specified filter". They check every key of the first matcher's index
//     entry, also those the other matchers then exclude. TS.QUERYINDEX,
//     which returns names only, checks nothing.

package server

import "github.com/rabbicse/distcache/src/internal/acl"

// keysNumKeys returns the KeysFunc of a command whose argument numIdx counts
// the keys that follow it; fixed are further key positions, such as a
// destination. When the count is not a positive integer or exceeds the
// arguments left, it reports no key at all, so nothing is locked: the handler
// must reply with an error before it touches any key.
func keysNumKeys(numIdx int, fixed ...int) KeysFunc {
	return func(args [][]byte) ([]int, bool) {
		if numIdx >= len(args) {
			return nil, false
		}
		n, ok := parseInt(args[numIdx])
		if !ok || n <= 0 || n > int64(len(args)-numIdx-1) {
			return nil, false
		}
		pos := make([]int, 0, len(fixed)+int(n))
		for _, p := range fixed {
			if p < len(args) {
				pos = append(pos, p)
			}
		}
		for i := range int(n) {
			pos = append(pos, numIdx+1+i)
		}
		return pos, false
	}
}

// keyReadable reports whether the client running c may read key, as
// RedisModule_ACLCheckKeyPermissions with REDISMODULE_CMD_KEY_ACCESS. It is
// for keys the command's key positions do not name; the declared ones are
// checked before the handler runs.
func (c *Ctx) keyReadable(key string) bool {
	if c.client == nil {
		return true
	}
	u := c.client.perms.Load()
	return u == nil || u.CheckKey(key, acl.PermRead)
}
