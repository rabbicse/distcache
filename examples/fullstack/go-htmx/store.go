package main

// store.go is the whole Redis layer of the app. Every DistCache command the
// leaderboard uses lives here, so it reads as a small catalogue of patterns:
//
//	sessions     HSET + EXPIRE on <prefix>session:<id>
//	rate limit   Lua script: INCR + PEXPIRE in one atomic call (fixed window)
//	leaderboard  MULTI { ZADD GT, ZSCORE, ZREVRANK }, MULTI { ZREVRANGE WITHSCORES, ZREVRANK, ZSCORE }
//	chat         XADD MAXLEN ~ 200, XREVRANGE COUNT n
//	live events  PUBLISH / SUBSCRIBE on <prefix>events
//	status       PING round trip time, INFO server
//
// backend-go (the React app's API) has a file of the same name and shape;
// only the HTTP side differs between the two.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrNoSession is returned when a session id is unknown or has expired.
var ErrNoSession = errors.New("no such session")

// Entry is one row of the leaderboard. Rank is 1-based.
type Entry struct {
	Rank  int64  `json:"rank"`
	Name  string `json:"name"`
	Score int64  `json:"score"`
}

// Message is one chat line, read back from the chat stream.
type Message struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
	TS   int64  `json:"ts"` // Unix milliseconds, taken from the stream ID
}

// Event is what travels over pub/sub and, unchanged, over Server-Sent Events.
type Event struct {
	Type    string   `json:"type"` // "score" or "chat"
	Name    string   `json:"name,omitempty"`
	Score   int64    `json:"score,omitempty"`
	Message *Message `json:"message,omitempty"`
}

// Status describes the server behind the app.
type Status struct {
	Server           string  `json:"server"` // "DistCache" or "Redis"
	RedisVersion     string  `json:"redisVersion"`
	DistCacheVersion string  `json:"distcacheVersion,omitempty"`
	PingMillis       float64 `json:"pingMs"`
}

// Store holds the client and the key namespace. Tests give each Store its own
// prefix so they never collide with each other or with a running app.
type Store struct {
	rdb    *redis.Client
	prefix string

	SessionTTL   time.Duration // idle lifetime of a session
	SessionLimit Limit         // score submits or chat lines per session
	IPLimit      Limit         // score submits or chat lines per client IP
	LoginLimit   Limit         // logins (new sessions) per client IP
	ChatMaxLen   int64         // approximate cap on the chat stream
	LeaderboardN int64
}

// Limit is a fixed-window rate limit: at most N actions per Window.
type Limit struct {
	N      int64
	Window time.Duration
}

// NewStore returns a Store using keys that start with prefix (e.g. "ex:fs:").
func NewStore(rdb *redis.Client, prefix string) *Store {
	return &Store{
		rdb:          rdb,
		prefix:       prefix,
		SessionTTL:   24 * time.Hour,
		SessionLimit: Limit{5, 10 * time.Second},
		IPLimit:      Limit{20, 10 * time.Second}, // looser: several players can share an IP
		LoginLimit:   Limit{20, time.Minute},
		ChatMaxLen:   200,
		LeaderboardN: 10,
	}
}

func (s *Store) key(parts ...string) string { return s.prefix + strings.Join(parts, ":") }

// Channel is the pub/sub channel every browser listens to.
func (s *Store) Channel() string { return s.key("events") }

// ---- sessions ---------------------------------------------------------------

// CreateSession stores a name-only session as a hash with a TTL and returns
// its random id (the cookie value).
func (s *Store) CreateSession(ctx context.Context, name string) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	k := s.key("session", id)
	_, err := s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.HSet(ctx, k, "name", name, "created", time.Now().Unix())
		p.Expire(ctx, k, s.SessionTTL)
		return nil
	})
	return id, err
}

// Session returns the name behind a session id and slides its TTL forward.
func (s *Store) Session(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", ErrNoSession
	}
	k := s.key("session", id)
	var name *redis.StringCmd
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		name = p.HGet(ctx, k, "name")
		p.Expire(ctx, k, s.SessionTTL)
		return nil
	})
	if errors.Is(err, redis.Nil) {
		return "", ErrNoSession
	}
	if err != nil {
		return "", err
	}
	return name.Val(), nil
}

// DeleteSession logs a session out.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	return s.rdb.Del(ctx, s.key("session", id)).Err()
}

// ---- rate limit -------------------------------------------------------------

// rateScript counts one action in a fixed window. INCR and PEXPIRE run as one
// atomic step, so a crash between them can never leave a counter without TTL.
// It returns the count so far and the milliseconds left in the window.
var rateScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return {n, redis.call('PTTL', KEYS[1])}
`)

// Allow records one action by who (a session id or a client IP, never the
// player name, which anyone can pick) and reports whether it is within l.
// When it is not, retry says how long until the window resets.
func (s *Store) Allow(ctx context.Context, action, who string, l Limit) (ok bool, retry time.Duration, err error) {
	res, err := rateScript.Run(ctx, s.rdb, []string{s.key("rate", action, who)}, l.Window.Milliseconds()).Int64Slice()
	if err != nil {
		return false, 0, err
	}
	return res[0] <= l.N, time.Duration(res[1]) * time.Millisecond, nil
}

// ---- leaderboard ------------------------------------------------------------

// SubmitScore keeps the player's best score (ZADD GT only ever raises it),
// returns the best score and 1-based rank, and announces the change.
func (s *Store) SubmitScore(ctx context.Context, name string, score int64) (best, rank int64, err error) {
	k := s.key("leaderboard")
	var sc *redis.FloatCmd
	var rk *redis.IntCmd
	_, err = s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.ZAddGT(ctx, k, redis.Z{Score: float64(score), Member: name})
		sc = p.ZScore(ctx, k, name)
		rk = p.ZRevRank(ctx, k, name)
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	best, rank = int64(sc.Val()), rk.Val()+1
	return best, rank, s.publish(ctx, Event{Type: "score", Name: name, Score: best})
}

// Board returns the best players, highest first, and the viewer's own row
// (nil when the viewer is "" or has no score yet). Both reads run in one
// MULTI so the list and the rank always describe the same moment.
func (s *Store) Board(ctx context.Context, viewer string) ([]Entry, *Entry, error) {
	k := s.key("leaderboard")
	var top *redis.ZSliceCmd
	var rk *redis.IntCmd
	var sc *redis.FloatCmd
	_, err := s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		top = p.ZRevRangeWithScores(ctx, k, 0, s.LeaderboardN-1)
		if viewer != "" {
			rk = p.ZRevRank(ctx, k, viewer)
			sc = p.ZScore(ctx, k, viewer)
		}
		return nil
	})
	if err != nil && !errors.Is(err, redis.Nil) { // nil reply = viewer not ranked
		return nil, nil, err
	}
	out := make([]Entry, len(top.Val()))
	for i, z := range top.Val() {
		out[i] = Entry{Rank: int64(i + 1), Name: z.Member.(string), Score: int64(z.Score)}
	}
	var me *Entry
	if rk != nil && rk.Err() == nil {
		me = &Entry{Rank: rk.Val() + 1, Name: viewer, Score: int64(sc.Val())}
	}
	return out, me, nil
}

// ---- chat -------------------------------------------------------------------

// PostChat appends a message to the capped chat stream and announces it.
func (s *Store) PostChat(ctx context.Context, name, text string) (Message, error) {
	id, err := s.rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: s.key("chat"),
		MaxLen: s.ChatMaxLen,
		Approx: true, // MAXLEN ~ 200: trim in whole nodes, cheaper than exact
		Values: []any{"name", name, "text", text},
	}).Result()
	if err != nil {
		return Message{}, err
	}
	m := Message{ID: id, Name: name, Text: text, TS: idMillis(id)}
	return m, s.publish(ctx, Event{Type: "chat", Message: &m})
}

// History returns the newest n chat messages, newest first.
func (s *Store) History(ctx context.Context, n int64) ([]Message, error) {
	xs, err := s.rdb.XRevRangeN(ctx, s.key("chat"), "+", "-", n).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Message, len(xs))
	for i, x := range xs {
		name, _ := x.Values["name"].(string)
		text, _ := x.Values["text"].(string)
		out[i] = Message{ID: x.ID, Name: name, Text: text, TS: idMillis(x.ID)}
	}
	return out, nil
}

// idMillis reads the millisecond time out of a stream ID ("1700000000000-0").
func idMillis(id string) int64 {
	ms, _ := strconv.ParseInt(strings.SplitN(id, "-", 2)[0], 10, 64)
	return ms
}

// ---- pub/sub ----------------------------------------------------------------

func (s *Store) publish(ctx context.Context, e Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.rdb.Publish(ctx, s.Channel(), b).Err()
}

// Subscribe opens a pub/sub connection on the events channel and waits until
// the server has confirmed the subscription, so nothing published afterwards
// can be missed. The caller must Close it.
func (s *Store) Subscribe(ctx context.Context) (*redis.PubSub, error) {
	ps := s.rdb.Subscribe(ctx, s.Channel())
	if _, err := ps.Receive(ctx); err != nil {
		ps.Close()
		return nil, err
	}
	return ps, nil
}

// ---- status -----------------------------------------------------------------

// Status measures one PING round trip and reads the version from INFO server.
// DistCache reports redis_version (the Redis release it matches) and its own
// distcache_version; a real Redis has only the first.
func (s *Store) Status(ctx context.Context) (Status, error) {
	start := time.Now()
	if err := s.rdb.Ping(ctx).Err(); err != nil {
		return Status{}, err
	}
	st := Status{Server: "Redis", PingMillis: float64(time.Since(start).Microseconds()) / 1000}
	info, err := s.rdb.Info(ctx, "server").Result()
	if err != nil {
		return st, err
	}
	for _, line := range strings.Split(info, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), ":")
		switch k {
		case "redis_version":
			st.RedisVersion = v
		case "distcache_version":
			st.DistCacheVersion = v
			st.Server = "DistCache"
		}
	}
	return st, nil
}
