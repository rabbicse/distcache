// Pub/Sub page: the active channels with their subscriber counts (GET
// /pubsub, refreshed through GET /pubsub/channels), a publish form (POST /pubsub/publish, run on the browser's data
// session), and a live subscription stream (GET /events/pubsub).
//
// Each stream opens its own server.Session, because a subscribed RESP
// session cannot run ordinary commands, and closes it when the browser goes
// away, the browser session ends or the console shuts down, so the
// subscription disappears from PUBSUB NUMSUB. The session's unread backlog
// is bounded by the server (8 MiB); a stream that falls that far behind is
// dropped and ends with an "event: stopped" note. The stream forwards every push
// as an "event: message" row and, once a second, an "event: rate" sparkline
// of messages per second over the last minute.
//
// Channel names, patterns and payloads reach HTML only through html/template;
// binary payloads are shown as hex and payloads are cut at payloadCap bytes.
// The 500-row view limit, pause/resume and clear are client-side
// (static/pubsub.js).

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
)

const (
	// maxSubTargets caps channels plus patterns on one stream.
	maxSubTargets = 20
	// maxPubSubStreams caps open subscription streams per browser session.
	maxPubSubStreams = 4
	// payloadCap is the longest payload prefix shown for one message.
	payloadCap = 4 << 10
	// pubsubViewRows is how many messages the page keeps on screen.
	pubsubViewRows = 500
	// maxListedChannels caps the active-channel table on the page.
	maxListedChannels = 100
	// maxPublishBody bounds the publish form (channel plus message).
	maxPublishBody = 1 << 20
	// rateBuckets is the length of the message-rate history, in seconds.
	rateBuckets = 60
	// rateEvery is the rate bucket width and the "rate" event period.
	rateEvery = time.Second
	// maxRowsPerTick caps message events sent per rate interval; the rest
	// are counted in the rate and reported as not shown, so a flood cannot
	// swamp the browser.
	maxRowsPerTick = 200
	// pushPoll is how long one ReadPush waits before the stream loop checks
	// for disconnects, ticks and shutdown again.
	pushPoll = 50 * time.Millisecond
)

// Errors from parseTargets; their text is shown to the user.
var (
	errNoTargets      = errors.New("enter at least one channel or pattern")
	errTooManyTargets = fmt.Errorf("at most %d channels and patterns per subscription", maxSubTargets)
)

// pubsubChannel is one row of the active-channel table.
type pubsubChannel struct {
	Name string // display form; hex when not printable
	Raw  string // the channel name itself, for data-channel
	Subs int64
	Href string // subscribes the page to this channel; "" when not linkable
}

// subTarget is one channel or pattern the page is subscribed to.
type subTarget struct {
	Kind string // "channel" or "pattern"
	Name string // display form
}

// pubsubView is the data for pubsub.html.
type pubsubView struct {
	Channels     []pubsubChannel
	MoreChannels int    // active channels beyond the table
	NumPat       int64  // PUBSUB NUMPAT
	ListError    string // set when the channel list could not be read
	Ch, Pat      string // the subscribe form's values, as submitted
	Error        string // why the requested subscription was refused
	Stream       string // the /events/pubsub URL; "" when not subscribed
	Targets      []subTarget
	Rate         rateView
	MaxRows      int
}

// pubsubMsg is one received message, as rendered by "pubsub-msg".
type pubsubMsg struct {
	Time      string
	Channel   string // display form
	Pattern   string // display form; "" for a plain channel message
	Payload   string // text, or space-separated hex when Binary
	Binary    bool
	Truncated bool
	Size      int // full payload length in bytes
}

// rateView is the data for "pubsub-rate".
type rateView struct {
	Spark   sparkView
	Total   int64 // messages in the window
	Skipped int64 // messages in the last interval not shown as rows
}

// publishView is the data for "pubsub-published".
type publishView struct {
	Channel   string
	Receivers int64
	Error     string
}

// splitTargets appends the comma-separated, trimmed, non-empty names in vals
// to dst, skipping repeats.
func splitTargets(dst []string, vals []string) []string {
	for _, v := range vals {
		for name := range strings.SplitSeq(v, ",") {
			if name = strings.TrimSpace(name); name != "" && !slices.Contains(dst, name) {
				dst = append(dst, name)
			}
		}
	}
	return dst
}

// parseTargets reads the ch and pat query parameters: each may repeat and
// holds comma-separated names (so a name containing a comma cannot be
// subscribed from the page). Together they must name 1 to maxSubTargets.
func parseTargets(q url.Values) (chs, pats []string, err error) {
	chs = splitTargets(nil, q["ch"])
	pats = splitTargets(nil, q["pat"])
	switch n := len(chs) + len(pats); {
	case n == 0:
		return nil, nil, errNoTargets
	case n > maxSubTargets:
		return nil, nil, errTooManyTargets
	}
	return chs, pats, nil
}

// streamQuery returns the canonical /events/pubsub query for chs and pats.
func streamQuery(chs, pats []string) string {
	q := url.Values{}
	if len(chs) > 0 {
		q.Set("ch", strings.Join(chs, ","))
	}
	if len(pats) > 0 {
		q.Set("pat", strings.Join(pats, ","))
	}
	return q.Encode()
}

// handlePubSub renders the page. With ch or pat in the query it also
// validates them and, when valid, connects the page to the stream. Without a
// server the page still renders, with the channel list marked unavailable.
func (c *Console) handlePubSub(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	q := r.URL.Query()
	v := &pubsubView{
		Ch: strings.Join(q["ch"], ","), Pat: strings.Join(q["pat"], ","),
		Rate: buildRate(make([]int64, rateBuckets), 0), MaxRows: pubsubViewRows,
	}
	status := http.StatusOK
	if q.Has("ch") || q.Has("pat") {
		chs, pats, err := parseTargets(q)
		if err != nil {
			v.Error, status = err.Error(), http.StatusBadRequest
		} else {
			v.Stream = "/events/pubsub?" + streamQuery(chs, pats)
			for _, ch := range chs {
				v.Targets = append(v.Targets, subTarget{Kind: "channel", Name: displayName(ch)})
			}
			for _, p := range pats {
				v.Targets = append(v.Targets, subTarget{Kind: "pattern", Name: displayName(p)})
			}
		}
	}
	c.fillChannels(s, v)
	p := page{Title: "Pub/Sub", Active: "pubsub", Insecure: c.insecure(), PubSub: v}
	p.setSession(s)
	c.render(w, status, "layout.html", p)
}

// fillChannels loads the active-channel table into v, turning a failure into
// the table's inline error.
func (c *Console) fillChannels(s *session, v *pubsubView) {
	switch err := loadChannels(s, v); {
	case errors.Is(err, errNoSession):
		v.ListError = "The console has no server attached."
	case err != nil:
		c.log.Warn("web pubsub channels", "err", err)
		v.ListError = "Could not read the active channels."
	}
}

// handleChannels renders the active-channel table alone; the page polls it
// (hx-trigger "load delay:1s, every 5s") so the list keeps up with
// subscriptions made after the page loaded, including the page's own stream.
func (c *Console) handleChannels(w http.ResponseWriter, r *http.Request) {
	v := &pubsubView{}
	c.fillChannels(sessionOf(r), v)
	c.renderFragment(w, "pubsub-channels", v)
}

// loadChannels fills the active-channel table from PUBSUB CHANNELS, NUMSUB
// and NUMPAT on the browser's data session.
func loadChannels(s *session, v *pubsubView) error {
	list, err := s.doOK("PUBSUB", "CHANNELS")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(list.Elems))
	for _, e := range list.Elems {
		names = append(names, string(e.Str))
	}
	if len(names) > maxListedChannels {
		v.MoreChannels = len(names) - maxListedChannels
		names = names[:maxListedChannels]
	}
	if len(names) > 0 {
		counts, err := s.doOK(append([]string{"PUBSUB", "NUMSUB"}, names...)...)
		if err != nil {
			return err
		}
		// RESP3 sends a map and RESP2 an array; both alternate name, count.
		subs := make(map[string]int64, len(names))
		for i := 0; i+1 < len(counts.Elems); i += 2 {
			subs[string(counts.Elems[i].Str)] = counts.Elems[i+1].Int
		}
		for _, n := range names {
			ch := pubsubChannel{Name: displayName(n), Raw: n, Subs: subs[n]}
			if !strings.Contains(n, ",") && strings.TrimSpace(n) == n {
				ch.Href = "/pubsub?" + streamQuery([]string{n}, nil)
			}
			v.Channels = append(v.Channels, ch)
		}
	}
	numPat, err := s.doOK("PUBSUB", "NUMPAT")
	if err != nil {
		return err
	}
	v.NumPat = numPat.Int
	return nil
}

// handlePublish runs PUBLISH on the browser's data session and returns the receiver
// count as a fragment. Errors are shown inline (status 200, so htmx swaps).
func (c *Console) handlePublish(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	r.Body = http.MaxBytesReader(w, r.Body, maxPublishBody)
	if err := r.ParseForm(); err != nil {
		c.renderFragment(w, "pubsub-published", publishView{Error: "message too large"})
		return
	}
	ch, msg := r.PostFormValue("channel"), r.PostFormValue("message")
	v := publishView{Channel: displayName(ch)}
	switch {
	case s.data == nil:
		v.Error = "console has no server attached"
	case ch == "":
		v.Error = "enter a channel"
	default:
		var res resp.Value
		err := s.withData(func(db *server.Session) error {
			return showInMonitor(db, func() (perr error) {
				res, perr = db.Exec("PUBLISH", ch, msg)
				return perr
			})
		})
		switch {
		case err != nil:
			c.log.Warn("web publish", "err", err)
			v.Error = "internal error publishing the message"
		case res.Type == '-' || res.Type == '!':
			v.Error = string(res.Str)
		default:
			v.Receivers = res.Int
		}
	}
	c.renderFragment(w, "pubsub-published", v)
}

// subscribe runs SUBSCRIBE and PSUBSCRIBE on a fresh stream session.
func subscribe(db *server.Session, chs, pats []string) error {
	for _, cmd := range []struct {
		name  string
		names []string
	}{{"SUBSCRIBE", chs}, {"PSUBSCRIBE", pats}} {
		if len(cmd.names) == 0 {
			continue
		}
		v, err := db.Exec(append([]string{cmd.name}, cmd.names...)...)
		if err != nil {
			return err
		}
		if v.Type == '-' || v.Type == '!' {
			return fmt.Errorf("%s: %s", cmd.name, v.Str)
		}
	}
	return nil
}

// handlePubSubStream is the SSE subscription stream. It is capped per
// browser session; its dedicated server session is closed on every exit.
func (c *Console) handlePubSubStream(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r)
	chs, pats, err := parseTargets(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if c.srv == nil {
		http.Error(w, "pub/sub unavailable", http.StatusServiceUnavailable)
		return
	}
	if s.pubsubStreams.Add(1) > maxPubSubStreams {
		s.pubsubStreams.Add(-1)
		http.Error(w, "too many open subscriptions for this session", http.StatusTooManyRequests)
		return
	}
	defer s.pubsubStreams.Add(-1)
	db := c.newHiddenSessionAs(s.user)
	defer db.Close()
	if c.streamPushLimit > 0 {
		db.SetPushLimit(c.streamPushLimit)
	}
	if err := subscribe(db, chs, pats); err != nil {
		c.log.Warn("web pubsub subscribe", "err", err)
		http.Error(w, "subscribe failed", http.StatusBadGateway)
		return
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !c.streamWrite(w, rc, []byte(": subscribed\n\n")) {
		return
	}
	c.pumpPubSub(w, r, rc, s, db)
}

// pumpPubSub forwards pushes from db until the client leaves, its session
// ends, a write fails or the console closes. It also sends the rate event
// every rateEvery and a keepalive comment every c.keepalive.
func (c *Console) pumpPubSub(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, s *session, db *server.Session) {
	keepalive := time.NewTicker(c.keepalive)
	defer keepalive.Stop()
	tick := time.NewTicker(rateEvery)
	defer tick.Stop()
	buckets := make([]int64, rateBuckets) // oldest first; the last is the newest full second
	var count, shown, skipped int64       // in the current interval
	for {
		select {
		case <-r.Context().Done():
			return
		case <-c.done:
			return
		case <-keepalive.C:
			if !c.sessionLive(s) || !c.streamWrite(w, rc, []byte(": keepalive\n\n")) {
				return
			}
		case <-tick.C:
			buckets = append(buckets[1:], count)
			f := c.rateFrame(buckets, skipped)
			count, shown, skipped = 0, 0, 0
			if !c.sessionLive(s) || (f != nil && !c.streamWrite(w, rc, f)) {
				return
			}
		default:
		}
		v, err := db.ReadPush(pushPoll)
		switch {
		case errors.Is(err, server.ErrNoPush):
			continue
		case errors.Is(err, server.ErrSessionOverflow):
			// Messages piled up faster than this stream could forward them,
			// so the server dropped the subscription, as Redis drops a slow
			// subscriber. Tell the page, which then stops reconnecting.
			c.log.Info("web pubsub stream dropped: too far behind", "user", s.user)
			if f := c.frame("stopped", "pubsub-stopped", nil); f != nil {
				c.streamWrite(w, rc, f)
			}
			return
		case errors.Is(err, server.ErrSessionRevoked):
			// The user lost a channel of this stream: the server ended the
			// subscription as it closes such a connection. The page may
			// reconnect, which subscribes again under the current rules.
			c.log.Info("web pubsub stream ended: subscription revoked by ACL", "user", s.user)
			return
		case err != nil:
			c.log.Warn("web pubsub read", "err", err)
			return
		}
		// Classify cheaply first: rows over the per-second cap are counted
		// but never decoded (hex formatting a payload is the costly part).
		if !isMessagePush(v) {
			continue
		}
		count++
		if shown == maxRowsPerTick {
			skipped++
			continue
		}
		m, ok := pushMessage(v, time.Now())
		if !ok {
			continue
		}
		shown++
		if f := c.messageFrame(m); f != nil && !c.streamWrite(w, rc, f) {
			return
		}
	}
}

// isMessagePush reports whether v is a "message" or "pmessage" push, the
// frames pushMessage decodes.
func isMessagePush(v resp.Value) bool {
	e := v.Elems
	switch {
	case len(e) == 3:
		return string(e[0].Str) == "message"
	case len(e) == 4:
		return string(e[0].Str) == "pmessage"
	}
	return false
}

// pushMessage decodes a "message" or "pmessage" push; anything else (such as
// a late subscribe confirmation) reports false. The payload is cut at
// payloadCap bytes, on a rune boundary when it is text.
func pushMessage(v resp.Value, at time.Time) (pubsubMsg, bool) {
	e := v.Elems
	if len(e) < 3 {
		return pubsubMsg{}, false
	}
	var pattern, channel, payload []byte
	switch kind := string(e[0].Str); {
	case kind == "message" && len(e) == 3:
		channel, payload = e[1].Str, e[2].Str
	case kind == "pmessage" && len(e) == 4:
		pattern, channel, payload = e[1].Str, e[2].Str, e[3].Str
	default:
		return pubsubMsg{}, false
	}
	m := pubsubMsg{Time: at.Format("15:04:05.000"), Channel: displayName(string(channel)), Size: len(payload)}
	if pattern != nil {
		m.Pattern = displayName(string(pattern))
	}
	shown := payload
	if len(shown) > payloadCap {
		shown, m.Truncated = shown[:payloadCap], true
	}
	if isPrintable(shown, m.Truncated) {
		m.Payload = strings.ToValidUTF8(string(shown), "") // drops a rune split by the cut
	} else {
		m.Binary, m.Payload = true, fmt.Sprintf("% x", shown)
	}
	return m, true
}

// buildRate builds the rate sparkline over buckets (messages per second,
// oldest first).
func buildRate(buckets []int64, skipped int64) rateView {
	vals := make([]float64, len(buckets))
	var total int64
	for i, n := range buckets {
		vals[i] = float64(n)
		total += n
	}
	sp := sparkLine("messages/s", "last 60 seconds", vals, rateBuckets, func(v float64) string { return strconv.FormatInt(int64(v), 10) })
	sp.Chart = "pubsub-rate"
	return rateView{Spark: sp, Total: total, Skipped: skipped}
}

// rateFrame renders the "rate" SSE event, or nil if the template fails.
func (c *Console) rateFrame(buckets []int64, skipped int64) []byte {
	return c.frame("rate", "pubsub-rate", buildRate(buckets, skipped))
}

// messageFrame renders one "message" SSE event, or nil if the template fails.
func (c *Console) messageFrame(m pubsubMsg) []byte {
	return c.frame("message", "pubsub-msg", m)
}

// frame renders template name with data as SSE event, or nil on failure.
func (c *Console) frame(event, name string, data any) []byte {
	var sb strings.Builder
	if err := c.tmpl.ExecuteTemplate(&sb, name, data); err != nil {
		c.log.Error("render pubsub frame", "name", name, "err", err)
		return nil
	}
	return sseFrame(event, []byte(sb.String()))
}
