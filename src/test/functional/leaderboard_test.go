// Functional scenario: a game leaderboard on a sorted set. Covers ZADD,
// ZINCRBY, ZREVRANGE WITHSCORES, ZRANK/ZREVRANK, lexicographic tie ordering
// and ZRANGEBYSCORE with LIMIT.
package functional_test

import "testing"

func TestLeaderboard_RankingAndTies(t *testing.T) {
	c, _ := newClient(t)
	expect(t, c, ":5", "ZADD", "lb", "100", "alice", "250", "bob", "250", "aaron", "75", "dave", "250", "carol")
	expect(t, c, ":0", "ZADD", "lb", "110", "alice") // update existing
	expect(t, c, `"260"`, "ZINCRBY", "lb", "10", "bob")
	expect(t, c, `"80"`, "ZINCRBY", "lb", "5", "dave")
	expect(t, c, `"20"`, "ZINCRBY", "lb", "20", "newbie") // creates the member

	// Descending by score; equal scores (aaron, carol: 250) sort reverse-lexicographically in ZREVRANGE.
	expect(t, c, `*["bob", "260", "carol", "250", "aaron", "250", "alice", "110"]`,
		"ZREVRANGE", "lb", "0", "3", "WITHSCORES")
	expect(t, c, `*["newbie", "20", "dave", "80", "alice", "110"]`, "ZRANGE", "lb", "0", "2", "WITHSCORES")
	// Ascending ties are lexicographic.
	expect(t, c, `*["aaron", "carol"]`, "ZRANGE", "lb", "3", "4")

	expect(t, c, ":0", "ZRANK", "lb", "newbie")
	expect(t, c, ":5", "ZRANK", "lb", "bob")
	expect(t, c, ":0", "ZREVRANK", "lb", "bob")
	expect(t, c, ":1", "ZREVRANK", "lb", "carol")
	expect(t, c, ":2", "ZREVRANK", "lb", "aaron")
	expect(t, c, "(nil)", "ZRANK", "lb", "ghost")
	expect(t, c, `*[:3, "110"]`, "ZREVRANK", "lb", "alice", "WITHSCORE")
	expect(t, c, `"110"`, "ZSCORE", "lb", "alice")
	expect(t, c, ":6", "ZCARD", "lb")
}

func TestLeaderboard_ScoreRanges(t *testing.T) {
	c, _ := newClient(t)
	for i := 1; i <= 10; i++ {
		c.DoS("ZADD", "lb", itoa(i*10), "p"+itoa(i))
	}
	expect(t, c, `*["p3", "p4", "p5"]`, "ZRANGEBYSCORE", "lb", "30", "50")
	expect(t, c, `*["p4", "p5"]`, "ZRANGEBYSCORE", "lb", "(30", "50")
	expect(t, c, `*["p5", "p6", "p7"]`, "ZRANGEBYSCORE", "lb", "30", "+inf", "LIMIT", "2", "3")
	expect(t, c, `*["p1", "10", "p2", "20"]`, "ZRANGEBYSCORE", "lb", "-inf", "20", "WITHSCORES")
	expect(t, c, `*["p10", "p9"]`, "ZREVRANGEBYSCORE", "lb", "+inf", "0", "LIMIT", "0", "2")
	expect(t, c, ":3", "ZCOUNT", "lb", "30", "50")
	expect(t, c, ":2", "ZREMRANGEBYSCORE", "lb", "-inf", "20")
	expect(t, c, ":8", "ZCARD", "lb")
	// Keep only the top 3 (trim by rank).
	expect(t, c, ":5", "ZREMRANGEBYRANK", "lb", "0", "-4")
	expect(t, c, `*["p8", "p9", "p10"]`, "ZRANGE", "lb", "0", "-1")
}

func TestLeaderboard_PopAndRemove(t *testing.T) {
	c, _ := newClient(t)
	c.DoS("ZADD", "lb", "1", "a", "2", "b", "3", "c")
	expect(t, c, `*["c", "3"]`, "ZPOPMAX", "lb")
	expect(t, c, `*["a", "1"]`, "ZPOPMIN", "lb")
	expect(t, c, ":1", "ZREM", "lb", "b")
	expect(t, c, ":0", "EXISTS", "lb")
}
