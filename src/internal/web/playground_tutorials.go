// Tutorials of the Playground page: short guided sequences of steps, each a
// sentence of explanation, the commands it runs and what the reply shows.
// Lines use $name placeholders (letters, digits, '_' and ':'), which the
// runner turns into keys and channels under pg:<tag>:<tutorial>:, so a
// tutorial never touches anything outside its own prefix.

package web

// pgLine is one command of a tutorial step.
type pgLine struct {
	// Line is the command in console syntax, with $name placeholders.
	Line string
	// Other runs the line on a second, temporary client (the WATCH demo).
	Other bool
	// Sub runs a SUBSCRIBE on a second client that listens for the rest of
	// the step; the message it receives is shown after the step's lines.
	Sub bool
}

// pgStep is one step of a tutorial.
type pgStep struct {
	// Say is the one-sentence explanation shown before the commands.
	Say   string
	Lines []pgLine
	// Then is the one-line "what happened", shown with the replies.
	Then string
}

// tutorial is one guided sequence on the Playground page.
type tutorial struct {
	// ID is the URL slug and the last part of the key prefix; [a-z-] only.
	ID      string
	Title   string
	Summary string
	Steps   []pgStep
}

// lines builds the lines of a step run on the main client.
func lines(ls ...string) []pgLine {
	out := make([]pgLine, len(ls))
	for i, l := range ls {
		out[i] = pgLine{Line: l}
	}
	return out
}

// stockScript is the Lua tutorial's script: take one item from a stock
// counter only when some is left, in one atomic step.
const stockScript = "local n = tonumber(redis.call('GET', KEYS[1]) or '0') if n > 0 then return redis.call('DECR', KEYS[1]) end return -1"

// tutorials lists the Playground tutorials in display order.
var tutorials = []tutorial{
	{
		ID: "first-steps", Title: "First steps",
		Summary: "Store a value, read it back, make it expire and count with INCR.",
		Steps: []pgStep{
			{Say: "SET stores a value under a key, the name you use to find it again.",
				Lines: lines(`SET $greeting "Hello, DistCache"`),
				Then:  "OK means the value was saved; a second SET on the same key would replace it."},
			{Say: "GET reads the value back by its key.",
				Lines: lines("GET $greeting"),
				Then:  "The server returned exactly the string you stored."},
			{Say: "EXPIRE gives the key a lifetime in seconds.",
				Lines: lines("EXPIRE $greeting 120"),
				Then:  "1 means the expiry was set: the key deletes itself after two minutes."},
			{Say: "TTL tells you how many seconds the key has left.",
				Lines: lines("TTL $greeting"),
				Then:  "The countdown has started; run TTL again in a few seconds and it is lower."},
			{Say: "INCR adds one to a number, creating it at 0 when the key does not exist.",
				Lines: lines("INCR $visits", "INCR $visits"),
				Then:  "Each INCR returns the new value; it is atomic, so two clients can never lose an update."},
		},
	},
	{
		ID: "caching", Title: "Caching with expiry",
		Summary: "The cache-aside pattern: miss, fill with a lifetime, hit.",
		Steps: []pgStep{
			{Say: "An application first asks the cache for the record it needs.",
				Lines: lines("GET $user:42"),
				Then:  "(nil) is a cache miss: the app would now load the user from its database."},
			{Say: "It stores what it loaded, with EX so the copy goes stale after 30 seconds at most.",
				Lines: lines(`SET $user:42 "{\"name\":\"Ada\",\"plan\":\"pro\"}" EX 30`),
				Then:  "The record is cached and will vanish by itself, so the cache never serves old data for long."},
			{Say: "The next request finds the record in the cache.",
				Lines: lines("GET $user:42"),
				Then:  "A cache hit: the answer came from memory without touching the database."},
			{Say: "TTL shows how long the cached copy has left.",
				Lines: lines("TTL $user:42"),
				Then:  "When this reaches 0 the key is gone and the next GET is a miss again."},
		},
	},
	{
		ID: "counters", Title: "Counters and rate limiting",
		Summary: "Atomic counters, and a fixed-window rate limiter built from INCR and EXPIRE.",
		Steps: []pgStep{
			{Say: "INCRBY adds any amount to a counter, such as page views.",
				Lines: lines("INCRBY $page:views 10"),
				Then:  "The counter was created and set to 10 in one step."},
			{Say: "INCR and DECR move it by one, atomically, however many clients do it at once.",
				Lines: lines("INCR $page:views", "DECR $page:views"),
				Then:  "Up to 11, then back to 10: every reply is the value after that change."},
			{Say: "A rate limiter counts one client's requests in a window; the first request also starts the 60-second window.",
				Lines: lines("INCR $rate:alice", "EXPIRE $rate:alice 60 NX"),
				Then:  "The count is 1 and the window runs for 60 seconds; NX leaves an existing window alone."},
			{Say: "Three more requests arrive; the app allows at most 3 per window.",
				Lines: lines("INCR $rate:alice", "INCR $rate:alice", "INCR $rate:alice"),
				Then:  "The fourth request saw 4, above the limit of 3, so the app would reject it."},
			{Say: "TTL shows when the window ends and the client may send requests again.",
				Lines: lines("TTL $rate:alice"),
				Then:  "When the key expires the count starts again from zero."},
		},
	},
	{
		ID: "hashes", Title: "Hashes for objects",
		Summary: "Keep an object's fields together in one key and change them one by one.",
		Steps: []pgStep{
			{Say: "HSET stores several fields of one object in a single key.",
				Lines: lines("HSET $user:1 name Ada email ada@example.com plan free"),
				Then:  "3 fields were created inside the hash."},
			{Say: "HGET reads one field without fetching the whole object.",
				Lines: lines("HGET $user:1 name"),
				Then:  "Only the name field came back."},
			{Say: "HINCRBY counts inside a field, and HSET on an existing field updates it.",
				Lines: lines("HINCRBY $user:1 logins 1", "HSET $user:1 plan pro"),
				Then:  "logins was created at 1; HSET replied 0 because plan already existed and was only updated."},
			{Say: "HGETALL returns every field and value.",
				Lines: lines("HGETALL $user:1"),
				Then:  "The whole object, four fields, as field/value pairs."},
		},
	},
	{
		ID: "queue", Title: "Lists as a job queue",
		Summary: "Producers push jobs, workers pop them in order, with a reliable hand-off.",
		Steps: []pgStep{
			{Say: "A producer pushes three jobs onto the left of a list.",
				Lines: lines("LPUSH $jobs email:1 email:2 email:3"),
				Then:  "The list now holds 3 jobs, the newest on the left."},
			{Say: "LRANGE shows the whole queue without changing it.",
				Lines: lines("LRANGE $jobs 0 -1"),
				Then:  "email:1, the oldest, is at the right end, which is where workers take from."},
			{Say: "A worker takes the oldest job from the right.",
				Lines: lines("RPOP $jobs"),
				Then:  "First in, first out: email:1 came off and is no longer in the list."},
			{Say: "For a reliable hand-off, LMOVE moves the job to a processing list, and LREM removes it when the work is done.",
				Lines: lines("LMOVE $jobs $processing RIGHT LEFT", "LREM $processing 1 email:2"),
				Then:  "If the worker had crashed, email:2 would still be waiting in the processing list."},
			{Say: "BRPOP waits for a job when the queue may be empty; here it waits at most 1 second.",
				Lines: lines("BRPOP $jobs 1"),
				Then:  "A job was there, so it returned at once with the list name and the job."},
			{Say: "Every job has been taken; EXISTS checks whether the queue key is still there.",
				Lines: lines("LLEN $jobs", "EXISTS $jobs"),
				Then:  "0 and 0: an empty list is deleted automatically, and the next LPUSH creates it again."},
		},
	},
	{
		ID: "sets", Title: "Sets and tags",
		Summary: "Unordered collections of unique members: tags, and what two posts share.",
		Steps: []pgStep{
			{Say: "SADD adds tags to two blog posts; a set keeps each member once.",
				Lines: lines("SADD $post:1:tags go cache redis go", "SADD $post:2:tags go database"),
				Then:  "The duplicate go was ignored, so the first set has 3 members, the second 2."},
			{Say: "SISMEMBER checks one member quickly, however large the set.",
				Lines: lines("SISMEMBER $post:1:tags cache"),
				Then:  "1 means cache is one of the first post's tags."},
			{Say: "SINTER finds the tags both posts share, SUNION every tag they use.",
				Lines: lines("SINTER $post:1:tags $post:2:tags", "SUNION $post:1:tags $post:2:tags"),
				Then:  "Only go is shared; together the posts use four different tags."},
			{Say: "SCARD counts the members.",
				Lines: lines("SCARD $post:1:tags"),
				Then:  "The first post has 3 tags."},
		},
	},
	{
		ID: "leaderboard", Title: "Sorted-set leaderboard",
		Summary: "Members kept in score order: add scores, raise one, read the top and a rank.",
		Steps: []pgStep{
			{Say: "ZADD adds players with their scores.",
				Lines: lines("ZADD $scores 120 alice 95 bob 150 carol"),
				Then:  "3 players joined the board, kept sorted by score."},
			{Say: "ZINCRBY adds points to one player.",
				Lines: lines("ZINCRBY $scores 40 bob"),
				Then:  "bob now has 135 points and moved up past alice."},
			{Say: "ZRANGE with REV reads the top of the board, highest first.",
				Lines: lines("ZRANGE $scores 0 2 REV WITHSCORES"),
				Then:  "carol leads, then bob, then alice, each with a score."},
			{Say: "ZREVRANK gives one player's position, counting from 0 at the top.",
				Lines: lines("ZREVRANK $scores bob"),
				Then:  "1 means bob is second."},
		},
	},
	{
		ID: "streams", Title: "Streams with a consumer group",
		Summary: "An append-only log that a group of workers shares, with acknowledgements.",
		Steps: []pgStep{
			{Say: "XADD appends entries to a stream; each has an ID and field/value pairs.",
				Lines: lines("XADD $orders 1-0 item book qty 1", "XADD $orders 2-0 item pen qty 3"),
				Then:  "Two orders are in the log, with IDs 1-0 and 2-0 (usually you pass * and the server picks the ID)."},
			{Say: "XGROUP CREATE makes a consumer group that reads the stream from the start.",
				Lines: lines("XGROUP CREATE $orders shipping 0"),
				Then:  "The group shipping exists and has not read anything yet."},
			{Say: "Two workers of the group each ask for one new entry.",
				Lines: lines("XREADGROUP GROUP shipping worker-1 COUNT 1 STREAMS $orders >", "XREADGROUP GROUP shipping worker-2 COUNT 1 STREAMS $orders >"),
				Then:  "The group handed each worker a different order, so the work is shared."},
			{Say: "worker-1 acknowledges its order; XPENDING lists what is still unacknowledged.",
				Lines: lines("XACK $orders shipping 1-0", "XPENDING $orders shipping"),
				Then:  "One order is still pending, held by worker-2 until it calls XACK."},
		},
	},
	{
		ID: "pubsub", Title: "Pub/Sub",
		Summary: "Send messages to whoever is listening on a channel, right now.",
		Steps: []pgStep{
			{Say: "PUBLISH sends a message on a channel and replies how many clients received it.",
				Lines: lines(`PUBLISH $news "Is anyone there?"`),
				Then:  "0: nobody was subscribed, so the message was simply dropped."},
			{Say: "A second client subscribes to the channel, then this client publishes again.",
				Lines: []pgLine{{Line: "SUBSCRIBE $news", Sub: true}, {Line: `PUBLISH $news "Hello, subscriber"`}},
				Then:  "PUBLISH replied 1, and the subscriber received the message the moment it was sent."},
			{Say: "Messages are not stored: a channel is not a key.",
				Lines: lines("EXISTS $news"),
				Then:  "0: nothing was kept. Use a list or a stream when messages must wait for a reader."},
		},
	},
	{
		ID: "transactions", Title: "Transactions",
		Summary: "MULTI/EXEC runs commands together; WATCH aborts when someone else got there first.",
		Steps: []pgStep{
			{Say: "MULTI starts queuing; EXEC runs every queued command at once, with nothing in between.",
				Lines: lines("SET $balance 100", "MULTI", "DECRBY $balance 30", "INCRBY $savings 30", "EXEC"),
				Then:  "The commands were QUEUED, then EXEC ran both and returned their replies together."},
			{Say: "WATCH makes EXEC run only if the watched key did not change; here nobody touches it.",
				Lines: lines("WATCH $balance", "GET $balance", "MULTI", "DECRBY $balance 10", "EXEC"),
				Then:  "The balance was unchanged since WATCH, so EXEC ran and it is now 60."},
			{Say: "This time a second client changes the balance between WATCH and EXEC.",
				Lines: []pgLine{{Line: "WATCH $balance"}, {Line: "SET $balance 500", Other: true}, {Line: "MULTI"}, {Line: "DECRBY $balance 10"}, {Line: "EXEC"}},
				Then:  "EXEC returned nil and ran nothing: the app would read the balance again and retry."},
			{Say: "GET confirms the transaction did not run.",
				Lines: lines("GET $balance"),
				Then:  "500, the other client's value, untouched by the aborted DECRBY."},
		},
	},
	{
		ID: "lua", Title: "Lua script",
		Summary: "Check and change data in one atomic step on the server.",
		Steps: []pgStep{
			{Say: "Put three items in stock.",
				Lines: lines("SET $stock 3"),
				Then:  "The stock counter is 3."},
			{Say: "EVAL runs a script that takes one item only if some is left; nothing else runs while it does.",
				Lines: lines(`EVAL "` + stockScript + `" 1 $stock`),
				Then:  "The script saw 3 and took one, so 2 are left."},
			{Say: "Three more buyers run the same script.",
				Lines: lines(`EVAL "`+stockScript+`" 1 $stock`, `EVAL "`+stockScript+`" 1 $stock`, `EVAL "`+stockScript+`" 1 $stock`),
				Then:  "1, then 0, then -1: the last buyer was told it is sold out, and stock never went below zero."},
		},
	},
	{
		ID: "geo", Title: "Geo search",
		Summary: "Store places by longitude and latitude, then find the ones nearby.",
		Steps: []pgStep{
			{Say: "GEOADD stores three cafés in Berlin by longitude and latitude.",
				Lines: lines("GEOADD $cafes 13.4050 52.5200 central 13.3777 52.5163 gate 13.4540 52.5076 east"),
				Then:  "3 places were added."},
			{Say: "GEODIST measures the distance between two of them.",
				Lines: lines("GEODIST $cafes central gate km"),
				Then:  "About 1.9 km lies between central and gate."},
			{Say: "GEOSEARCH finds the cafés within 3 km of where you stand, nearest first.",
				Lines: lines("GEOSEARCH $cafes FROMLONLAT 13.40 52.52 BYRADIUS 3 km ASC WITHDIST"),
				Then:  "central and gate are close enough; east, about 4 km away, is left out."},
		},
	},
	{
		ID: "probabilistic", Title: "Bloom filter and friends",
		Summary: "Answer \"seen before?\" and \"how many?\" in a few bytes, with a small error.",
		Steps: []pgStep{
			{Say: "BF.ADD puts e-mail addresses into a Bloom filter, created on first use.",
				Lines: lines("BF.ADD $seen alice@example.com", "BF.ADD $seen bob@example.com"),
				Then:  "Each true means the item is new to the filter."},
			{Say: "BF.EXISTS asks whether an address was added.",
				Lines: lines("BF.EXISTS $seen alice@example.com", "BF.EXISTS $seen carol@example.com"),
				Then:  "alice: true (probably added); carol: false (certainly not). A Bloom filter never misses an item it holds."},
			{Say: "A HyperLogLog counts distinct visitors in at most 12 KB, however many there are.",
				Lines: lines("PFADD $visitors alice bob carol alice", "PFCOUNT $visitors"),
				Then:  "alice came twice but is counted once: 3 distinct visitors."},
		},
	},
	{
		ID: "vectors", Title: "Vector search",
		Summary: "Store embeddings and find the most similar items, the core of AI search.",
		Steps: []pgStep{
			{Say: "VADD stores items with a vector each; real embeddings have hundreds of numbers, these have three.",
				Lines: lines("VADD $docs VALUES 3 0.9 0.1 0.0 cats NOQUANT", "VADD $docs VALUES 3 0.8 0.3 0.0 dogs NOQUANT",
					"VADD $docs VALUES 3 0.0 0.2 0.9 cars NOQUANT", "VADD $docs VALUES 3 0.1 0.1 0.95 trucks NOQUANT"),
				Then: "Four items are in the vector set: two animals, two vehicles."},
			{Say: "VCARD and VDIM describe the set.",
				Lines: lines("VCARD $docs", "VDIM $docs"),
				Then:  "4 items, each with a 3-number vector."},
			{Say: "VSIM finds the items closest to a query vector, as a search for \"pets\" would.",
				Lines: lines("VSIM $docs VALUES 3 1 0 0 WITHSCORES COUNT 2"),
				Then:  "cats and dogs come first; a score near 1 means very similar."},
			{Say: "VSIM with ELE uses a stored item as the query: \"more like this\".",
				Lines: lines("VSIM $docs ELE cars WITHSCORES COUNT 2"),
				Then:  "cars itself, then trucks, its nearest neighbour."},
		},
	},
}

// lookupTutorial finds a tutorial by ID.
func lookupTutorial(id string) (*tutorial, int, bool) {
	for i := range tutorials {
		if tutorials[i].ID == id {
			return &tutorials[i], i, true
		}
	}
	return nil, -1, false
}
