// Operations: the checks and upstream commands of the key and publish
// operations, and how an upstream reply becomes the client's result. The
// single-operation routes and POST /v1/batch both go through these
// functions, so a batch op is checked, built and answered exactly as the
// route it stands for.

package api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// opKind is one of the API's operations.
type opKind uint8

// The operations, numbered as the Op oneof of gateway.proto.
const (
	opGet     = opKind(pbcodec.OpGet)
	opPut     = opKind(pbcodec.OpPut)
	opDelete  = opKind(pbcodec.OpDelete)
	opIncr    = opKind(pbcodec.OpIncr)
	opMGet    = opKind(pbcodec.OpMGet)
	opPublish = opKind(pbcodec.OpPublish)
)

// The words of the upstream commands. They are shared and never modified.
var (
	wordGet     = []byte("GET")
	wordSet     = []byte("SET")
	wordDel     = []byte("DEL")
	wordIncrBy  = []byte("INCRBY")
	wordPublish = []byte("PUBLISH")
	wordEX      = []byte("EX")
	wordNX      = []byte("NX")
	wordXX      = []byte("XX")
)

// Answers that need no allocation.
var (
	errNotFound    = &apiError{http.StatusNotFound, "not_found", "no such key"}
	errExists      = &apiError{http.StatusPreconditionFailed, "precondition_failed", "the key exists (nx)"}
	errMissing     = &apiError{http.StatusPreconditionFailed, "precondition_failed", "the key does not exist (xx)"}
	errRateLimited = &apiError{http.StatusTooManyRequests, "rate_limited", "too many requests for this token"}
)

// errPublishReply is the failure of a PUBLISH that got no integer reply.
var errPublishReply = errors.New("upstream: PUBLISH reply is not an integer")

// command is one checked operation: the upstream command, and what the
// client named, for turning the reply into the client's result.
type command struct {
	kind opKind
	name string   // get: the client's key, echoed in the answer
	key  []byte   // the prefixed key or channel the command is routed by
	args [][]byte // the upstream command; nil for an mget
	keys []string // mget: the client's keys
	full [][]byte // mget: the prefixed keys
	xx   bool     // put: the condition is xx, for the 412 message
}

// upstreamCmd returns c as a command of an upstream batch.
func (c *command) upstreamCmd() upstream.Cmd {
	if c.kind == opMGet {
		return upstream.Cmd{Keys: c.full}
	}
	return upstream.Cmd{Key: c.key, Args: c.args}
}

// forbiddenError is the answer to an operation the token does not grant.
func forbiddenError(op auth.Op) *apiError {
	return &apiError{http.StatusForbidden, "forbidden", "the token does not allow " + op.String()}
}

// allow checks that g grants op.
func allow(g *auth.Grant, op auth.Op) *apiError {
	if !g.Allows(op) {
		return forbiddenError(op)
	}
	return nil
}

// keyFor checks that g grants op and returns key with g's key prefix: the
// first check of every key operation.
func (s *Server) keyFor(g *auth.Grant, op auth.Op, key string) ([]byte, *apiError) {
	if e := allow(g, op); e != nil {
		return nil, e
	}
	return s.fullKey(g, key)
}

// channelFor checks that g may publish and returns channel with g's channel
// prefix.
func (s *Server) channelFor(g *auth.Grant, channel string) ([]byte, *apiError) {
	if e := allow(g, auth.OpPublish); e != nil {
		return nil, e
	}
	return s.fullChannel(g, channel)
}

// mgetKeys checks the keys of an mget (1 to MaxMGet, each a valid name) and
// returns them with g's key prefix. The caller has checked OpRead.
func (s *Server) mgetKeys(g *auth.Grant, keys []string) ([][]byte, *apiError) {
	if len(keys) == 0 || len(keys) > s.cfg.MaxMGet {
		return nil, badRequest("keys must hold 1 to " + strconv.Itoa(s.cfg.MaxMGet) + " keys")
	}
	full := make([][]byte, len(keys))
	for i, k := range keys {
		var e *apiError
		if full[i], e = s.fullKey(g, k); e != nil {
			return nil, e
		}
	}
	return full, nil
}

// checkValue applies MaxValue to a stored value or a published message.
func (s *Server) checkValue(v []byte, field string) *apiError {
	if len(v) > s.cfg.MaxValue {
		return tooLarge(field, int64(s.cfg.MaxValue))
	}
	return nil
}

// decodeText turns the text of a JSON value or message into bytes by its
// encoding: "utf8" (or empty) or "base64".
func decodeText(field, text, enc string) ([]byte, *apiError) {
	switch enc {
	case "", "utf8":
		return []byte(text), nil
	case "base64":
		b, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return nil, badRequest(field + " is not valid base64")
		}
		return b, nil
	}
	return nil, badRequest("encoding must be utf8 or base64")
}

// getCommand is GET key; name is the client's key.
func getCommand(name string, key []byte) command {
	return command{kind: opGet, name: name, key: key, args: [][]byte{wordGet, key}}
}

// putCommand checks a put's options and returns its SET command, whose
// value, args[2], the caller fills in. ttl is in seconds and applies when
// hasTTL is set.
func (s *Server) putCommand(key []byte, hasTTL bool, ttl int64, nx, xx bool) (command, *apiError) {
	if hasTTL && (ttl <= 0 || (s.cfg.MaxTTL > 0 && ttl > s.cfg.MaxTTL)) {
		msg := "ttl must be a positive number of seconds"
		if s.cfg.MaxTTL > 0 {
			msg += " up to " + strconv.FormatInt(s.cfg.MaxTTL, 10)
		}
		return command{}, badRequest(msg)
	}
	if nx && xx {
		return command{}, badRequest("nx and xx exclude each other")
	}
	args := make([][]byte, 3, 6)
	args[0], args[1] = wordSet, key
	if hasTTL {
		args = append(args, wordEX, strconv.AppendInt(nil, ttl, 10))
	}
	if nx {
		args = append(args, wordNX)
	} else if xx {
		args = append(args, wordXX)
	}
	return command{kind: opPut, key: key, args: args, xx: xx}, nil
}

// deleteCommand is DEL key.
func deleteCommand(key []byte) command {
	return command{kind: opDelete, key: key, args: [][]byte{wordDel, key}}
}

// incrCommand is INCRBY key by.
func incrCommand(key []byte, by int64) command {
	return command{kind: opIncr, key: key, args: [][]byte{wordIncrBy, key, strconv.AppendInt(nil, by, 10)}}
}

// mgetCommand is an MGET of full, the prefixed form of keys.
func mgetCommand(keys []string, full [][]byte) command {
	return command{kind: opMGet, keys: keys, full: full}
}

// publishCommand is PUBLISH channel msg.
func publishCommand(channel, msg []byte) command {
	return command{kind: opPublish, key: channel, args: [][]byte{wordPublish, channel, msg}}
}

// opResult is the answer to one operation: an error, or its result.
type opResult struct {
	kind   opKind
	status int       // the HTTP status the operation's route answers
	err    *apiError // the error answer, or nil
	cause  error     // the upstream failure behind err, for the log
	name   string    // get: the client's key
	value  []byte    // get: the value
	n      int64     // delete: keys removed; incr: the new value; publish: receivers
	keys   []string  // mget: the client's keys
	values []upstream.Value
}

// failed is the result of an operation answered with e.
func failed(kind opKind, e *apiError) opResult {
	return opResult{kind: kind, status: e.status, err: e}
}

// outcome turns the upstream reply to c, or the failure that kept it, into
// the client's result. It does not log: the caller decides how.
func (s *Server) outcome(c *command, v upstream.Value, err error) opResult {
	if err == nil {
		err = v.Err()
	}
	if err == nil && c.kind == opPublish && v.Kind != upstream.KindInt {
		err = errPublishReply
	}
	if err != nil {
		status, code, msg := classify(err)
		return opResult{kind: c.kind, status: status, err: &apiError{status, code, msg}, cause: err}
	}
	res := opResult{kind: c.kind, status: http.StatusOK}
	switch c.kind {
	case opGet:
		if v.Null {
			return failed(c.kind, errNotFound)
		}
		res.name, res.value = c.name, v.Str
	case opPut:
		if v.Null {
			if c.xx {
				return failed(c.kind, errMissing)
			}
			return failed(c.kind, errExists)
		}
	case opDelete, opIncr, opPublish:
		res.n = v.Int
	case opMGet:
		res.keys, res.values = c.keys, v.Array
	}
	return res
}

// respond writes the result of a single-operation route, as protobuf when
// the client asked for it, else as JSON. An upstream failure is logged
// first, unless the client has gone.
func (s *Server) respond(w http.ResponseWriter, r *http.Request, res *opResult) {
	if res.err != nil {
		if res.cause != nil {
			if r.Context().Err() != nil {
				return // the client is gone; nobody reads the answer
			}
			s.logUpstream(r, res.status, res.cause)
		}
		res.err.write(w)
		return
	}
	if wantsProto(w) {
		buf := getBuffer()
		buf.b = res.appendProto(buf.b)
		writeBody(w, http.StatusOK, ctypeProto, buf.b)
		putBuffer(buf)
		return
	}
	switch res.kind {
	case opGet:
		writeJSON(w, http.StatusOK, encodeValue(res.name, res.value))
	case opPut:
		writeJSON(w, http.StatusOK, map[string]bool{"stored": true})
	case opDelete:
		writeJSON(w, http.StatusOK, map[string]int64{"deleted": res.n})
	case opIncr:
		writeJSON(w, http.StatusOK, map[string]int64{"value": res.n})
	case opPublish:
		writeJSON(w, http.StatusOK, map[string]int64{"receivers": res.n})
	case opMGet:
		out := make([]*valueJSON, len(res.values))
		for i, v := range res.values {
			if found(v) {
				ev := encodeValue(res.keys[i], v.Str)
				out[i] = &ev
			}
		}
		writeJSON(w, http.StatusOK, map[string][]*valueJSON{"values": out})
	}
}

// found reports whether v, an element of an MGET reply, holds a value.
func found(v upstream.Value) bool { return v.Kind == upstream.KindBulk && !v.Null }
