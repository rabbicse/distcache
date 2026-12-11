// Tests for the Pub/Sub page: publishing from the browser session, the SSE
// subscription stream (channels, patterns, rate sparkline), its limits, and
// that a stream's dedicated server session goes away with the browser.

package web

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// sseEvent is one parsed server-sent event; comment holds a ": ..." line
// that arrived on its own.
type sseEvent struct {
	event, data, comment string
}

// readSSE parses the stream the way a browser does (CR, LF and CRLF all end
// a line) and sends each event or comment on the returned channel, which is
// closed when body ends.
func readSSE(body io.Reader) <-chan sseEvent {
	out := make(chan sseEvent, 64)
	go func() {
		defer close(out)
		br := bufio.NewReader(body)
		var ev sseEvent
		var data []string
		for {
			line, err := readSSELine(br)
			if err != nil {
				return
			}
			switch {
			case line == "":
				if ev.event != "" || data != nil {
					ev.data = strings.Join(data, "\n")
					out <- ev
				}
				ev, data = sseEvent{}, nil
			case strings.HasPrefix(line, ":"):
				out <- sseEvent{comment: strings.TrimSpace(line[1:])}
			case strings.HasPrefix(line, "event:"):
				ev.event = strings.TrimSpace(line[len("event:"):])
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(line[len("data:"):], " "))
			}
		}
	}()
	return out
}

// readSSELine returns one line without its terminator (CR, LF or CRLF).
func readSSELine(br *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		c, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		switch c {
		case '\n':
			return b.String(), nil
		case '\r':
			if next, err := br.Peek(1); err == nil && next[0] == '\n' {
				_, _ = br.ReadByte()
			}
			return b.String(), nil
		}
		b.WriteByte(c)
	}
}

// pubsubStream is an open /events/pubsub connection.
type pubsubStream struct {
	resp   *http.Response
	events <-chan sseEvent
	cancel context.CancelFunc
}

// openPubSub opens /events/pubsub?query as the env's browser. It does not
// check the status; see subscribed.
func openPubSub(t *testing.T, base string, e *consoleEnv, query string) *pubsubStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events/pubsub?"+query, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	req.AddCookie(e.ck)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	st := &pubsubStream{resp: res, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		_ = res.Body.Close()
	})
	if res.StatusCode == http.StatusOK {
		st.events = readSSE(res.Body)
	}
	return st
}

// subscribed opens a stream and waits until its subscriptions are active.
func subscribed(t *testing.T, base string, e *consoleEnv, query string) *pubsubStream {
	t.Helper()
	st := openPubSub(t, base, e, query)
	if st.resp.StatusCode != http.StatusOK {
		t.Fatalf("stream %q: got status %d, want 200", query, st.resp.StatusCode)
	}
	if ct := st.resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("got content type %q, want text/event-stream", ct)
	}
	st.next(t, "", 2*time.Second, func(ev sseEvent) bool { return ev.comment == "subscribed" })
	return st
}

// next returns the first event named name (any event when name is "") that
// satisfies match, failing if none arrives within d.
func (st *pubsubStream) next(t *testing.T, name string, d time.Duration, match func(sseEvent) bool) sseEvent {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case ev, ok := <-st.events:
			if !ok {
				t.Fatalf("stream ended while waiting for %q", name)
			}
			if (name == "" || ev.event == name) && (match == nil || match(ev)) {
				return ev
			}
		case <-timeout:
			t.Fatalf("no %q event within %v", name, d)
		}
	}
}

// numSub returns PUBSUB NUMSUB for channel.
func numSub(t *testing.T, e *consoleEnv, channel string) int64 {
	t.Helper()
	v, err := e.srv.Exec("PUBSUB", "NUMSUB", channel)
	if err != nil || len(v.Elems) != 2 {
		t.Fatalf("PUBSUB NUMSUB %s: %v %+v", channel, err, v)
	}
	return v.Elems[1].Int
}

// publish runs PUBLISH on its own server session, as a RESP client would.
func publish(t *testing.T, e *consoleEnv, channel, msg string) {
	t.Helper()
	if _, err := e.srv.Exec("PUBLISH", channel, msg); err != nil {
		t.Fatalf("PUBLISH %s: %v", channel, err)
	}
}

func newPubSubServer(t *testing.T) (*consoleEnv, *httptest.Server) {
	t.Helper()
	e := newConsoleEnv(t)
	ts := httptest.NewServer(e.c.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(http.DefaultClient.CloseIdleConnections)
	return e, ts
}

func TestPubSub_PublishReturnsReceivers(t *testing.T) {
	e := newConsoleEnv(t)
	sub := e.srv.NewSession()
	t.Cleanup(sub.Close)
	if v, err := sub.Exec("SUBSCRIBE", "news"); err != nil || v.Type == '-' {
		t.Fatalf("SUBSCRIBE: %v %+v", err, v)
	}
	tests := []struct {
		channel string
		want    string
	}{
		{"news", `data-receivers="1"`},
		{"nobody", `data-receivers="0"`},
	}
	for _, tt := range tests {
		rec := e.post(t, "/pubsub/publish", url.Values{"channel": {tt.channel}, "message": {"hello"}})
		if rec.Code != http.StatusOK {
			t.Fatalf("publish %s: got status %d, want 200", tt.channel, rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, tt.want) {
			t.Fatalf("publish %s: got %q, want %s", tt.channel, body, tt.want)
		}
	}
	v, err := sub.ReadPush(time.Second)
	if err != nil || len(v.Elems) != 3 || string(v.Elems[2].Str) != "hello" {
		t.Fatalf("subscriber got %+v, %v; want the published message", v, err)
	}
	if rec := e.post(t, "/pubsub/publish", url.Values{"channel": {""}, "message": {"x"}}); !strings.Contains(rec.Body.String(), "form-error") {
		t.Fatalf("empty channel: got %q, want an inline error", rec.Body.String())
	}
}

func TestPubSub_StreamReceivesMessages(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "ch=news")
	for i := 1; i <= 3; i++ {
		publish(t, e, "news", "m"+strconv.Itoa(i))
	}
	deadline := time.Now().Add(2 * time.Second)
	for i := 1; i <= 3; i++ {
		ev := st.next(t, "message", time.Until(deadline), nil)
		if want := ">m" + strconv.Itoa(i) + "<"; !strings.Contains(ev.data, want) {
			t.Fatalf("message %d: got %q, want payload %s", i, ev.data, want)
		}
		if !strings.Contains(ev.data, ">news<") {
			t.Fatalf("message %d: got %q, want channel news", i, ev.data)
		}
	}
}

func TestPubSub_PatternSubscribe(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "pat="+url.QueryEscape("news.*"))
	publish(t, e, "sport", "goal")
	publish(t, e, "news.tech", "chips")
	ev := st.next(t, "message", 2*time.Second, nil)
	if strings.Contains(ev.data, "goal") || strings.Contains(ev.data, "sport") {
		t.Fatalf("pattern news.* received a sport message: %q", ev.data)
	}
	for _, want := range []string{">chips<", ">news.tech<", ">news.*<"} {
		if !strings.Contains(ev.data, want) {
			t.Fatalf("got %q, want it to contain %s", ev.data, want)
		}
	}
}

func TestPubSub_DisconnectUnsubscribes(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "ch=news")
	if n := numSub(t, e, "news"); n != 1 {
		t.Fatalf("got NUMSUB %d while streaming, want 1", n)
	}
	if n := e.s.pubsubStreams.Load(); n != 1 {
		t.Fatalf("got %d open streams, want 1", n)
	}
	st.cancel()
	_ = st.resp.Body.Close()
	deadline := time.Now().Add(time.Second)
	for numSub(t, e, "news") != 0 || e.s.pubsubStreams.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("after disconnect: NUMSUB %d, open streams %d; want 0 and 0", numSub(t, e, "news"), e.s.pubsubStreams.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPubSub_StreamEndsOnConsoleClose(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "ch=news")
	closed := make(chan struct{})
	go func() {
		_ = e.c.Close()
		close(closed)
	}()
	for range st.events { // drained until the server ends the stream
	}
	<-closed
	if n := numSub(t, e, "news"); n != 0 {
		t.Fatalf("got NUMSUB %d after console close, want 0", n)
	}
	waitFor(t, "stream count to drop", func() bool { return e.s.pubsubStreams.Load() == 0 })
}

func TestPubSub_StreamStopsWhenSessionOverflows(t *testing.T) {
	e, ts := newPubSubServer(t)
	e.c.streamPushLimit = 1024
	st := subscribed(t, ts.URL, e, "ch=news")
	// One message larger than the limit overflows the stream's session at
	// once, as a backlog would; no race with the stream's reader.
	publish(t, e, "news", strings.Repeat("x", 2048))
	ev := st.next(t, "stopped", 2*time.Second, nil)
	if !strings.Contains(ev.data, "data-stopped") || !strings.Contains(ev.data, "Subscribe again") {
		t.Fatalf("stopped frame lacks the note: %q", ev.data)
	}
	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-st.events:
		case <-timeout:
			t.Fatal("stream still open after the stopped event")
		}
	}
	waitFor(t, "subscription and stream count to go", func() bool {
		return numSub(t, e, "news") == 0 && e.s.pubsubStreams.Load() == 0
	})
}

func TestPubSub_Limits(t *testing.T) {
	e, ts := newPubSubServer(t)
	many := make([]string, maxSubTargets+1)
	for i := range many {
		many[i] = "c" + strconv.Itoa(i)
	}
	bad := []string{
		"ch=" + strings.Join(many, ","),
		"ch=" + strings.Join(many[:11], ",") + "&pat=" + strings.Join(many[11:], ","),
		"",
		"ch=+,+",
	}
	for _, q := range bad {
		if st := openPubSub(t, ts.URL, e, q); st.resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q: got status %d, want 400", q, st.resp.StatusCode)
		}
	}
	if st := openPubSub(t, ts.URL, e, "ch="+strings.Join(many[:maxSubTargets], ",")); st.resp.StatusCode != http.StatusOK {
		t.Fatalf("%d channels: got status %d, want 200", maxSubTargets, st.resp.StatusCode)
	} else {
		st.cancel()
	}
	waitFor(t, "stream count to drop", func() bool { return e.s.pubsubStreams.Load() == 0 })

	var open []*pubsubStream
	for i := range maxPubSubStreams {
		open = append(open, subscribed(t, ts.URL, e, "ch=s"+strconv.Itoa(i)))
	}
	if st := openPubSub(t, ts.URL, e, "ch=extra"); st.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream %d: got status %d, want 429", maxPubSubStreams+1, st.resp.StatusCode)
	}
	open[0].cancel()
	waitFor(t, "a stream slot to free", func() bool { return e.s.pubsubStreams.Load() == maxPubSubStreams-1 })
	subscribed(t, ts.URL, e, "ch=again")
}

func TestPubSub_HostilePayloadEscaped(t *testing.T) {
	e, ts := newPubSubServer(t)
	const evilCh = "<script>alert(1)</script>"
	st := subscribed(t, ts.URL, e, "ch="+url.QueryEscape(evilCh))
	publish(t, e, evilCh, `"><img src=x onerror=alert(1)>`)
	// A lone CR ends an SSE line, so unescaped it would retitle or split the frame.
	publish(t, e, evilCh, "line1\revent: rate\rdata: <b>forged</b>\r\r\nlast")
	for i := range 2 {
		ev := st.next(t, "", 2*time.Second, func(ev sseEvent) bool { return ev.event != "rate" })
		if ev.event != "message" {
			t.Fatalf("frame %d: got event %q (data %q), want message", i, ev.event, ev.data)
		}
		for _, bad := range []string{"<script", "<img", "<b>"} {
			if strings.Contains(ev.data, bad) {
				t.Fatalf("frame %d: unescaped %s in %q", i, bad, ev.data)
			}
		}
		if i == 1 && (!strings.Contains(ev.data, "line1") || !strings.Contains(ev.data, "last")) {
			t.Fatalf("CR/LF payload split across frames: %q", ev.data)
		}
	}

	// The page lists the channel through html/template too.
	_, body := e.get("/pubsub", nil)
	if strings.Contains(body, "<script>alert") {
		t.Fatal("page shows the channel name unescaped")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("page does not list the active channel: %s", body)
	}
}

func TestPubSub_BinaryAndLongPayloads(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "ch=bin")
	publish(t, e, "bin", "\x00\xff\x10")
	ev := st.next(t, "message", 2*time.Second, nil)
	if !strings.Contains(ev.data, "00 ff 10") || !strings.Contains(ev.data, "data-binary") {
		t.Fatalf("binary payload: got %q, want hex 00 ff 10", ev.data)
	}
	long := strings.Repeat("a", payloadCap) + strings.Repeat("Z", 100)
	publish(t, e, "bin", long)
	ev = st.next(t, "message", 2*time.Second, nil)
	if strings.Contains(ev.data, "Z") || !strings.Contains(ev.data, strings.Repeat("a", payloadCap)) {
		t.Fatalf("long payload not cut at %d bytes", payloadCap)
	}
	if !strings.Contains(ev.data, "data-truncated") || !strings.Contains(ev.data, strconv.Itoa(len(long))) {
		t.Fatalf("long payload: no truncation note with the full size in %q", ev.data[len(ev.data)-300:])
	}
}

func TestPubSub_RequiresSessionAndCSRF(t *testing.T) {
	e := newConsoleEnv(t)
	r := httptest.NewRequest(http.MethodPost, "/pubsub/publish", strings.NewReader("channel=news&message=x"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(e.ck)
	rec := httptest.NewRecorder()
	e.c.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("publish without CSRF: got %d, want 403", rec.Code)
	}
	for _, p := range []string{"/pubsub", "/events/pubsub?ch=news"} {
		rec := authedGet(e.c, p, nil, nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s without session: got %d %q, want redirect to /login", p, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestPubSub_PageListsChannels(t *testing.T) {
	e := newConsoleEnv(t)
	sub := e.srv.NewSession()
	t.Cleanup(sub.Close)
	for _, args := range [][]string{{"SUBSCRIBE", "orders", "alerts"}, {"PSUBSCRIBE", "log.*"}} {
		if v, err := sub.Exec(args...); err != nil || v.Type == '-' {
			t.Fatalf("%v: %v %+v", args, err, v)
		}
	}
	code, body := e.get("/pubsub", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	for _, want := range []string{`data-channel="orders"`, `data-channel="alerts"`, `data-subs="1"`, `data-numpat="1"`,
		`hx-post="/pubsub/publish"`, `src="/static/pubsub.js?v=`} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %s", want)
		}
	}
	if strings.Contains(body, "sse-connect") {
		t.Fatal("page connects a stream before anything was subscribed")
	}

	code, body = e.get("/pubsub?ch=orders,alerts&pat="+url.QueryEscape("log.*"), nil)
	if code != http.StatusOK || !strings.Contains(body, `sse-connect="/events/pubsub?ch=orders%2Calerts&amp;pat=log.%2A"`) {
		t.Fatalf("subscribed page: status %d, no stream for orders,alerts + log.*", code)
	}
	for _, want := range []string{`sse-swap="rate"`, `data-chart="pubsub-rate"`, `sse-swap="message"`, `data-max="500"`,
		`sse-close="stopped"`, `sse-swap="stopped"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("subscribed page lacks %s", want)
		}
	}
	names := make([]string, maxSubTargets+1)
	for i := range names {
		names[i] = "x" + strconv.Itoa(i)
	}
	code, body = e.get("/pubsub?ch="+strings.Join(names, ","), nil)
	if code != http.StatusBadRequest || strings.Contains(body, "sse-connect") || !strings.Contains(body, "form-error") {
		t.Fatalf("too many targets: got status %d, want 400 with an inline error and no stream", code)
	}
}

func TestPubSub_RateEvent(t *testing.T) {
	e, ts := newPubSubServer(t)
	st := subscribed(t, ts.URL, e, "ch=news")
	for i := range 10 {
		publish(t, e, "news", "r"+strconv.Itoa(i))
	}
	deadline := time.Now().Add(2500 * time.Millisecond)
	ev := st.next(t, "rate", time.Until(deadline), nil)
	if !strings.Contains(ev.data, `data-chart="pubsub-rate"`) {
		t.Fatalf("rate frame lacks the sparkline: %q", ev.data)
	}
	if !strings.Contains(ev.data, `data-total="10"`) {
		st.next(t, "rate", time.Until(deadline), func(ev sseEvent) bool { return strings.Contains(ev.data, `data-total="10"`) })
	}
}

func TestPubSub_PushMessage(t *testing.T) {
	bulk := func(s string) resp.Value { return resp.Value{Type: '$', Str: []byte(s)} }
	tests := []struct {
		name              string
		v                 resp.Value
		ok                bool
		channel, pattern  string
		payload           string
		binary, truncated bool
	}{
		{"message", resp.Value{Type: '*', Elems: []resp.Value{bulk("message"), bulk("c"), bulk("hi")}}, true, "c", "", "hi", false, false},
		{"pmessage", resp.Value{Type: '>', Elems: []resp.Value{bulk("pmessage"), bulk("n.*"), bulk("n.x"), bulk("yo")}}, true, "n.x", "n.*", "yo", false, false},
		{"subscribe confirmation", resp.Value{Type: '*', Elems: []resp.Value{bulk("subscribe"), bulk("c"), {Type: ':', Int: 1}}}, false, "", "", "", false, false},
		{"short", resp.Value{Type: '*', Elems: []resp.Value{bulk("message")}}, false, "", "", "", false, false},
		{"binary", resp.Value{Type: '*', Elems: []resp.Value{bulk("message"), bulk("c"), bulk("\x01\x02")}}, true, "c", "", "01 02", true, false},
		{"cut mid-rune", resp.Value{Type: '*', Elems: []resp.Value{bulk("message"), bulk("c"), bulk(strings.Repeat("a", payloadCap-1) + "é")}}, true, "c", "", strings.Repeat("a", payloadCap-1), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isMessagePush(tt.v); got != tt.ok {
				t.Fatalf("isMessagePush: got %v, want %v", got, tt.ok)
			}
			m, ok := pushMessage(tt.v, time.Unix(0, 0))
			if ok != tt.ok {
				t.Fatalf("got ok %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			if m.Channel != tt.channel || m.Pattern != tt.pattern || m.Payload != tt.payload || m.Binary != tt.binary || m.Truncated != tt.truncated {
				t.Fatalf("got %+v", m)
			}
		})
	}
}

func TestPubSub_SSEFrameEscapesCR(t *testing.T) {
	got := sseFrame("message", []byte("<li>a\r\nb\rc</li>\n"))
	want := "event: message\ndata: <li>a&#13;\ndata: b&#13;c</li>\n\n"
	if !bytes.Equal(got, []byte(want)) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPubSub_ChannelListRefreshes(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/pubsub", nil)
	for _, want := range []string{`hx-get="/pubsub/channels"`, `hx-trigger="load delay:1s, every 5s"`, `hx-swap="innerHTML"`, "No channel has subscribers."} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %s", want)
		}
	}
	sub := e.srv.NewSession()
	t.Cleanup(sub.Close)
	if _, err := sub.Exec("SUBSCRIBE", "late"); err != nil {
		t.Fatal(err)
	}
	code, frag := e.get("/pubsub/channels", map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("/pubsub/channels: status %d", code)
	}
	if strings.Contains(frag, "<html") || !strings.Contains(frag, `data-channel="late"`) || !strings.Contains(frag, "Active channels") {
		t.Fatalf("/pubsub/channels fragment: %s", frag)
	}
}

func TestPubSub_TargetChipsSeparated(t *testing.T) {
	e := newConsoleEnv(t)
	_, body := e.get("/pubsub?ch=orders,alerts&pat="+url.QueryEscape("news.*"), nil)
	if strings.Contains(body, `</span><span class="chip`) {
		t.Fatalf("subscription chips run together: %s", body)
	}
	if !strings.Contains(body, `>orders</span> <span class="chip`) {
		t.Fatalf("chips lack a separator: %s", body)
	}
}
