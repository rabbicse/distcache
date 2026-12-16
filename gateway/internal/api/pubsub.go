// Publish and subscribe: POST /v1/publish/{channel}, POST /v1/tickets and
// GET /v1/subscribe/{channel} as Server-Sent Events. Channels get the
// token's channel prefix like keys get the key prefix.

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// fullChannel validates channel and returns it with g's channel prefix.
func (s *Server) fullChannel(g *auth.Grant, channel string) ([]byte, *apiError) {
	if e := s.checkName(channel, "channel"); e != nil {
		return nil, e
	}
	return []byte(g.ChannelPrefix + channel), nil
}

// publish answers POST /v1/publish/{channel} with the number of receivers.
// The body is the raw message, or JSON {"message": "...", "encoding": ...}.
func (s *Server) publish(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	full, e := s.channelFor(g, r.PathValue("channel"))
	if e == nil {
		e = onlyParams(r)
	}
	if e != nil {
		e.write(w)
		return
	}
	msg, e := s.readPayload(w, r, "message")
	if e != nil {
		e.write(w)
		return
	}
	c := publishCommand(full, msg)
	ctx, cancel := s.upstreamCtx(r)
	defer cancel()
	n, err := s.up.Publish(ctx, s.creds(g), full, msg)
	res := s.outcome(&c, upstream.Value{Kind: upstream.KindInt, Int: n}, err)
	s.respond(w, r, &res)
}

// issueTicket answers POST /v1/tickets {"channel": "..."} with a single-use
// ticket for GET /v1/subscribe/{channel}?ticket=..., for browsers, whose
// EventSource cannot send an Authorization header.
func (s *Server) issueTicket(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	if !g.Allows(auth.OpSubscribe) {
		forbidden(w, auth.OpSubscribe)
		return
	}
	var body struct {
		Channel string `json:"channel"`
	}
	if e := s.decodeJSON(w, r, &body); e != nil {
		e.write(w)
		return
	}
	if _, e := s.fullChannel(g, body.Channel); e != nil {
		e.write(w)
		return
	}
	id, err := s.tickets.Issue(g.Name, body.Channel, s.cfg.Now())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "too_many_tickets", "too many outstanding tickets; retry shortly")
		return
	}
	// A ticket is a secret: never compressed, so no BREACH-style length
	// oracle can recover it (see compress.go).
	writeJSONAs(w, http.StatusOK, map[string]any{"ticket": id, "expires_in": int(s.tickets.TTL().Seconds())}, false)
}

// subscribe answers GET /v1/subscribe/{channel} with an event stream. It
// authenticates with a bearer token or a ?ticket= from POST /v1/tickets.
// Events:
//
//	event: subscribed   data: {"channel": "..."}
//	event: message      data: {"channel": "...", "data": "...", "encoding": "utf8"|"base64"}
//	event: error        data: {"code": "upstream_closed"|"shutting_down"}   (then the stream ends)
//
// plus a comment line every KeepAlive.
func (s *Server) subscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	channel := r.PathValue("channel")
	var g *auth.Grant
	if q := r.URL.Query(); q.Has("ticket") {
		name, ok := s.tickets.Redeem(q.Get("ticket"), channel, s.cfg.Now())
		if ok {
			g, ok = s.tokens.ByName(name)
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "invalid_ticket", "the ticket is unknown, used, expired or for another channel")
			return
		}
	} else {
		var ok bool
		if g, ok = s.tokens.Lookup(bearer(r)); !ok {
			unauthorized(w, r)
			return
		}
	}
	if !s.admit(w, r, g) {
		return
	}
	if !g.Allows(auth.OpSubscribe) {
		forbidden(w, auth.OpSubscribe)
		return
	}
	full, e := s.fullChannel(g, channel)
	if e == nil {
		e = onlyParams(r, "ticket")
	}
	if e != nil {
		e.write(w)
		return
	}
	// Each stream holds an upstream connection: cap them per token and in
	// total.
	if g.Streams.Add(1) > int64(g.MaxSubscriptions) {
		g.Streams.Add(-1)
		writeError(w, http.StatusTooManyRequests, "too_many_streams", "the token has too many open streams")
		return
	}
	defer g.Streams.Add(-1)
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		writeError(w, http.StatusServiceUnavailable, "too_many_streams", "the gateway has too many open streams")
		return
	}

	ctx, cancel := s.upstreamCtx(r)
	sub, err := s.up.Subscribe(ctx, s.creds(g), full)
	cancel()
	if err != nil {
		s.upstreamError(w, r, err)
		return
	}
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	send := func(chunk string) bool {
		// The deadline must outlast the quiet time until the next
		// keep-alive: over HTTP/2 an expired write deadline resets the
		// stream even when nothing is being written. A reader that stalls a
		// write for StallTimeout past that is dropped.
		_ = rc.SetWriteDeadline(time.Now().Add(s.cfg.KeepAlive + s.cfg.StallTimeout))
		if _, err := fmt.Fprint(w, chunk); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	hello, _ := json.Marshal(map[string]string{"channel": channel})
	if !send("retry: 3000\nevent: subscribed\ndata: " + string(hello) + "\n\n") {
		return
	}
	tick := time.NewTicker(s.cfg.KeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.closing:
			send("event: error\ndata: {\"code\":\"shutting_down\"}\n\n")
			return
		case m, ok := <-sub.Messages():
			if !ok {
				s.log.Warn("subscription ended by upstream", "token", g.Name, "err", sub.Err())
				send("event: error\ndata: {\"code\":\"upstream_closed\"}\n\n")
				return
			}
			ev := encodeValue(channel, m.Payload)
			data, _ := json.Marshal(struct {
				Channel  string `json:"channel"`
				Data     string `json:"data"`
				Encoding string `json:"encoding"`
			}{channel, ev.Value, ev.Encoding})
			if !send("event: message\ndata: " + string(data) + "\n\n") {
				return
			}
		case <-tick.C:
			if !send(": keepalive\n\n") {
				return
			}
		}
	}
}
