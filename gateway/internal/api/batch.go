// POST /v1/batch: many operations in one request. Each op is checked by the
// same functions as its own route (ops.go) and takes a token from the rate
// limiter as its own request would; the checked ops run as one pipeline
// upstream (per node on a cluster) and the answer holds one result per op,
// in request order.

package api

import (
	"math"
	"math/bits"
	"net/http"
	"strconv"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/upstream"
)

// batchOp is one decoded operation of a batch, from JSON or protobuf.
type batchOp struct {
	kind   opKind
	name   string   // the key, or the channel of a publish
	keys   []string // mget
	value  []byte   // put: the value; publish: the message
	ttl    int64    // put, when hasTTL
	hasTTL bool
	nx, xx bool  // put
	by     int64 // incr (1 unless given)
	// paramErr refuses a field that does not apply to the op, as a route
	// refuses an unknown query parameter; valueErr refuses a value or
	// message that could not be decoded.
	paramErr, valueErr *apiError
}

// opJSON is one operation of a JSON batch. Pointers tell a field that is
// absent from one that is zero.
type opJSON struct {
	Op       string   `json:"op"`
	Key      string   `json:"key"`
	Keys     []string `json:"keys"`
	Channel  string   `json:"channel"`
	Value    *string  `json:"value"`
	Message  *string  `json:"message"`
	Encoding string   `json:"encoding"`
	TTL      *int64   `json:"ttl"`
	NX       bool     `json:"nx"`
	XX       bool     `json:"xx"`
	By       *int64   `json:"by"`
}

// The fields of a JSON op, as bits, for checking which apply to it.
const (
	fieldKey uint16 = 1 << iota
	fieldKeys
	fieldChannel
	fieldValue
	fieldMessage
	fieldEncoding
	fieldTTL
	fieldNX
	fieldXX
	fieldBy
)

// fieldNames names the field bits, lowest first.
var fieldNames = [...]string{"key", "keys", "channel", "value", "message", "encoding", "ttl", "nx", "xx", "by"}

// opFields are the fields that apply to each operation.
var opFields = [...]uint16{
	opGet:     fieldKey,
	opPut:     fieldKey | fieldValue | fieldEncoding | fieldTTL | fieldNX | fieldXX,
	opDelete:  fieldKey,
	opIncr:    fieldKey | fieldBy,
	opMGet:    fieldKeys,
	opPublish: fieldChannel | fieldMessage | fieldEncoding,
}

// opByName returns the operation a JSON op names, or 0.
func opByName(name string) opKind {
	switch name {
	case "get":
		return opGet
	case "put":
		return opPut
	case "delete":
		return opDelete
	case "incr":
		return opIncr
	case "mget":
		return opMGet
	case "publish":
		return opPublish
	}
	return 0
}

// present returns the fields o sets.
func (o *opJSON) present() uint16 {
	var f uint16
	set := func(on bool, bit uint16) {
		if on {
			f |= bit
		}
	}
	set(o.Key != "", fieldKey)
	set(o.Keys != nil, fieldKeys)
	set(o.Channel != "", fieldChannel)
	set(o.Value != nil, fieldValue)
	set(o.Message != nil, fieldMessage)
	set(o.Encoding != "", fieldEncoding)
	set(o.TTL != nil, fieldTTL)
	set(o.NX, fieldNX)
	set(o.XX, fieldXX)
	set(o.By != nil, fieldBy)
	return f
}

// jsonOps turns the ops of a JSON batch into batchOps. An unknown op name
// refuses the whole batch; a field that does not apply, or a value that
// cannot be decoded, refuses only its op.
func jsonOps(in []opJSON) ([]batchOp, *apiError) {
	ops := make([]batchOp, len(in))
	for i := range in {
		o, op := &in[i], &ops[i]
		op.kind = opByName(o.Op)
		if op.kind == 0 {
			return nil, badRequest("ops[" + strconv.Itoa(i) + "]: unknown op " + strconv.Quote(o.Op))
		}
		if extra := o.present() &^ opFields[op.kind]; extra != 0 {
			op.paramErr = badRequest("field " + strconv.Quote(fieldNames[bits.TrailingZeros16(extra)]) + " does not apply to " + o.Op)
		}
		switch op.kind {
		case opGet, opDelete:
			op.name = o.Key
		case opPut:
			op.name, op.nx, op.xx = o.Key, o.NX, o.XX
			if o.TTL != nil {
				op.ttl, op.hasTTL = *o.TTL, true
			}
			op.value, op.valueErr = jsonText("value", o.Value, o.Encoding)
		case opIncr:
			op.name, op.by = o.Key, 1
			if o.By != nil {
				op.by = *o.By
			}
		case opMGet:
			op.keys = o.Keys
		case opPublish:
			op.name = o.Channel
			op.value, op.valueErr = jsonText("message", o.Message, o.Encoding)
		}
	}
	return ops, nil
}

// jsonText decodes the value or message of a JSON op, which is required.
func jsonText(field string, text *string, enc string) ([]byte, *apiError) {
	if text == nil {
		return nil, badRequest("missing field " + strconv.Quote(field))
	}
	return decodeText(field, *text, enc)
}

// checkBatchLen refuses a batch without ops or with more than MaxBatch.
func (s *Server) checkBatchLen(n int) *apiError {
	if n == 0 || n > s.cfg.MaxBatch {
		return badRequest("ops must hold 1 to " + strconv.Itoa(s.cfg.MaxBatch) + " operations")
	}
	return nil
}

// readBatch reads and decodes a batch body: JSON, or a protobuf
// BatchRequest.
func (s *Server) readBatch(w http.ResponseWriter, r *http.Request) ([]batchOp, *apiError) {
	switch mediaType(r) {
	case ctypeJSON:
		var body struct {
			Ops []opJSON `json:"ops"`
		}
		if e := s.decodeJSON(w, r, &body); e != nil {
			return nil, e
		}
		if e := s.checkBatchLen(len(body.Ops)); e != nil {
			return nil, e
		}
		return jsonOps(body.Ops)
	case ctypeProto:
		raw, e := s.readBody(w, r)
		if e != nil {
			return nil, e
		}
		return s.protoOps(raw)
	}
	return nil, unsupportedMedia("application/json or application/x-protobuf")
}

// prepare checks op as its own route would, in the same order, and
// returns its command.
func (s *Server) prepare(g *auth.Grant, op *batchOp) (command, *apiError) {
	switch op.kind {
	case opGet:
		key, e := s.keyFor(g, auth.OpRead, op.name)
		if e == nil {
			e = op.paramErr
		}
		if e != nil {
			return command{}, e
		}
		return getCommand(op.name, key), nil
	case opPut:
		key, e := s.keyFor(g, auth.OpWrite, op.name)
		if e == nil {
			e = op.paramErr
		}
		if e != nil {
			return command{}, e
		}
		c, e := s.putCommand(key, op.hasTTL, op.ttl, op.nx, op.xx)
		if e == nil {
			e = op.valueErr
		}
		if e == nil {
			e = s.checkValue(op.value, "value")
		}
		if e != nil {
			return command{}, e
		}
		c.args[2] = op.value
		return c, nil
	case opDelete:
		key, e := s.keyFor(g, auth.OpWrite, op.name)
		if e == nil {
			e = op.paramErr
		}
		if e != nil {
			return command{}, e
		}
		return deleteCommand(key), nil
	case opIncr:
		key, e := s.keyFor(g, auth.OpWrite, op.name)
		if e == nil {
			e = op.paramErr
		}
		if e != nil {
			return command{}, e
		}
		return incrCommand(key, op.by), nil
	case opMGet:
		e := allow(g, auth.OpRead)
		if e == nil {
			e = op.paramErr
		}
		if e != nil {
			return command{}, e
		}
		full, e := s.mgetKeys(g, op.keys)
		if e != nil {
			return command{}, e
		}
		return mgetCommand(op.keys, full), nil
	case opPublish:
		ch, e := s.channelFor(g, op.name)
		if e == nil {
			e = op.paramErr
		}
		if e == nil {
			e = op.valueErr
		}
		if e == nil {
			e = s.checkValue(op.value, "message")
		}
		if e != nil {
			return command{}, e
		}
		return publishCommand(ch, op.value), nil
	}
	return command{}, badRequest("unknown op") // the decoders refuse unknown ops first
}

// batch answers POST /v1/batch {"ops": [...]} with {"results": [...]} (or a
// BatchRequest with a BatchResponse), one result per op in request order. A refused or failed op does not fail the
// batch: the answer is 200 with that op's error. A malformed batch is 400.
func (s *Server) batch(w http.ResponseWriter, r *http.Request, g *auth.Grant) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	if e := onlyParams(r); e != nil {
		e.write(w)
		return
	}
	ops, e := s.readBatch(w, r)
	if e != nil {
		e.write(w)
		return
	}
	results := make([]opResult, len(ops))
	cmds := make([]command, len(ops))
	sent := make([]upstream.Cmd, 0, len(ops))
	at := make([]int, 0, len(ops)) // the op of each sent command
	now := s.cfg.Now()
	var retry time.Duration
	for i := range ops {
		// Admitting the request took the first op's token; every other op
		// takes one of its own, as its own request would have.
		if i > 0 {
			if ok, wait := g.Limiter().Allow(now); !ok {
				results[i] = failed(ops[i].kind, errRateLimited)
				retry = max(retry, wait)
				continue
			}
		}
		c, e := s.prepare(g, &ops[i])
		if e != nil {
			results[i] = failed(ops[i].kind, e)
			continue
		}
		cmds[i] = c
		sent = append(sent, c.upstreamCmd())
		at = append(at, i)
	}
	if len(sent) > 0 {
		ctx, cancel := s.upstreamCtx(r)
		replies := s.up.Batch(ctx, s.creds(g), sent)
		cancel()
		failures := 0
		var first *opResult
		for j, rep := range replies {
			i := at[j]
			results[i] = s.outcome(&cmds[i], rep.Value, rep.Err)
			if results[i].cause != nil {
				failures++
				if first == nil {
					first = &results[i]
				}
			}
		}
		if first != nil {
			if r.Context().Err() != nil {
				return // the client is gone; nobody reads the answer
			}
			s.logUpstream(r, first.status, first.cause, "failed_ops", failures)
		}
	}
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
	}
	buf := getBuffer()
	if wantsProto(w) {
		for i := range results {
			buf.b = results[i].appendProtoResult(buf.b)
		}
		writeBody(w, http.StatusOK, ctypeProto, buf.b)
		putBuffer(buf)
		return
	}
	b := append(buf.b, `{"results":[`...)
	for i := range results {
		if i > 0 {
			b = append(b, ',')
		}
		b = results[i].appendJSON(b)
	}
	buf.b = append(b, "]}\n"...)
	writeBody(w, http.StatusOK, ctypeJSON, buf.b)
	putBuffer(buf)
}
