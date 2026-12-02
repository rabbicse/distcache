// Functional scenario: pub/sub notifications. SUBSCRIBE/PSUBSCRIBE with
// publishers, per-channel ordering, PUBSUB introspection and keyspace
// notifications enabled through CONFIG SET notify-keyspace-events.
package functional_test

import (
	"fmt"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// readMsg reads one push/array message and renders it.
func readMsg(t *testing.T, c *testutil.Client) string {
	t.Helper()
	v, err := c.Read()
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	return testutil.Render(v, false)
}

// subscribe sends a subscribe-family command and checks the confirmation.
func subscribe(t *testing.T, c *testutil.Client, want string, args ...string) {
	t.Helper()
	if err := c.Send(args...); err != nil {
		t.Fatal(err)
	}
	if got := readMsg(t, c); got != want {
		t.Fatalf("%v confirmation = %s, want %s", args, got, want)
	}
}

func TestPubSub_ChannelDeliveryAndOrdering(t *testing.T) {
	pub, addr := newClient(t)
	sub1 := testutil.MustDial(t, addr)
	sub2 := testutil.MustDial(t, addr)
	subscribe(t, sub1, `*["subscribe", "news", :1]`, "SUBSCRIBE", "news")
	subscribe(t, sub2, `*["subscribe", "news", :1]`, "SUBSCRIBE", "news")
	expect(t, pub, `*["news", :2]`, "PUBSUB", "NUMSUB", "news")
	expect(t, pub, `*["news", :2, "other", :0]`, "PUBSUB", "NUMSUB", "news", "other")
	expect(t, pub, `*["news"]`, "PUBSUB", "CHANNELS")
	expect(t, pub, ":0", "PUBLISH", "nobody", "x")

	const n = 100
	for i := range n {
		if got := pub.DoS("PUBLISH", "news", itoa(i)); got != ":2" {
			t.Fatalf("PUBLISH = %s, want :2", got)
		}
	}
	for _, s := range []*testutil.Client{sub1, sub2} {
		for i := range n {
			if got, want := readMsg(t, s), fmt.Sprintf(`*["message", "news", %q]`, itoa(i)); got != want {
				t.Fatalf("message %d = %s, want %s", i, got, want)
			}
		}
	}
	subscribe(t, sub1, `*["unsubscribe", "news", :0]`, "UNSUBSCRIBE", "news")
	expect(t, pub, ":1", "PUBLISH", "news", "after")
	expect(t, pub, `*["news", :1]`, "PUBSUB", "NUMSUB", "news")
}

func TestPubSub_PatternSubscriptions(t *testing.T) {
	pub, addr := newClient(t)
	sub := testutil.MustDial(t, addr)
	subscribe(t, sub, `*["psubscribe", "news.*", :1]`, "PSUBSCRIBE", "news.*")
	subscribe(t, sub, `*["subscribe", "news.sport", :2]`, "SUBSCRIBE", "news.sport")
	expect(t, pub, ":1", "PUBSUB", "NUMPAT")
	// A channel matching both the pattern and an exact subscription is
	// delivered twice, as "message" and "pmessage".
	expect(t, pub, ":2", "PUBLISH", "news.sport", "goal")
	got := []string{readMsg(t, sub), readMsg(t, sub)}
	want := map[string]bool{
		`*["message", "news.sport", "goal"]`:            true,
		`*["pmessage", "news.*", "news.sport", "goal"]`: true,
	}
	for _, g := range got {
		if !want[g] {
			t.Fatalf("unexpected delivery %s", g)
		}
		delete(want, g)
	}
	expect(t, pub, ":1", "PUBLISH", "news.tech", "chip")
	if got := readMsg(t, sub); got != `*["pmessage", "news.*", "news.tech", "chip"]` {
		t.Fatalf("got %s", got)
	}
	expect(t, pub, ":0", "PUBLISH", "weather", "rain")
}

func TestPubSub_KeyspaceNotifications(t *testing.T) {
	c, addr := newClient(t)
	// Off by default: nothing is published until enabled.
	expect(t, c, "+OK", "CONFIG", "SET", "notify-keyspace-events", "KEA")
	sub := testutil.MustDial(t, addr)
	subscribe(t, sub, `*["psubscribe", "__keyspace@0__:*", :1]`, "PSUBSCRIBE", "__keyspace@0__:*")
	subscribe(t, sub, `*["psubscribe", "__keyevent@0__:*", :2]`, "PSUBSCRIBE", "__keyevent@0__:*")

	c.DoS("SET", "user:1", "x")
	pair := func(key, event string) {
		t.Helper()
		got := map[string]bool{readMsg(t, sub): true, readMsg(t, sub): true}
		w1 := fmt.Sprintf(`*["pmessage", "__keyspace@0__:*", "__keyspace@0__:%s", %q]`, key, event)
		w2 := fmt.Sprintf(`*["pmessage", "__keyevent@0__:*", "__keyevent@0__:%s", %q]`, event, key)
		if !got[w1] || !got[w2] {
			t.Fatalf("notifications for %s %s = %v", event, key, got)
		}
	}
	pair("user:1", "set")
	c.DoS("DEL", "user:1")
	pair("user:1", "del")
	c.DoS("SET", "temp", "x", "PX", "50")
	pair("temp", "set")
	pair("temp", "expired") // delivered by active or lazy expiry
}
