// Protobuf bodies, chosen per request: request bodies sent as
// application/x-protobuf are decoded with pbcodec, and responses are
// protobuf when Accept names application/x-protobuf. JSON stays the default.
// The messages are in gateway/proto/gateway.proto.

package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/gateway/internal/pbcodec"
)

// The media types of request and response bodies.
const (
	ctypeJSON  = "application/json"
	ctypeProto = "application/x-protobuf"
)

// mediaType returns the media type of the request body, lower case and
// without parameters, or "" when there is none or it does not parse.
func mediaType(r *http.Request) string {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return ""
	}
	return mt
}

// wantsProto reports whether the response written to w is to be protobuf:
// whether the request's Accept header names application/x-protobuf. It
// works it out once per request.
func wantsProto(w http.ResponseWriter) bool {
	sw, ok := w.(*statusWriter)
	if !ok {
		return false
	}
	if !sw.negotiated {
		sw.negotiated = true
		sw.proto = strings.Contains(sw.req.Get("Accept"), ctypeProto)
	}
	return sw.proto
}

// errProtoBody is the answer to a protobuf body that does not decode.
var errProtoBody = badRequest("invalid protobuf body")

// unsupportedMedia is the answer to a body of a type the route does not
// take; types lists those it does.
func unsupportedMedia(types string) *apiError {
	return &apiError{http.StatusUnsupportedMediaType, "unsupported_media_type", "the body must be " + types}
}

// readBody reads the whole request body, at most MaxBody bytes.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request) ([]byte, *apiError) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody))
	if err != nil {
		if isTooLarge(err) {
			return nil, tooLarge("request body", s.cfg.MaxBody)
		}
		return nil, badRequest("could not read the body")
	}
	return b, nil
}

// decodeProtoKeys decodes an MGetRequest, refusing more than MaxMGet keys
// with the message of the JSON route.
func (s *Server) decodeProtoKeys(body []byte) ([]string, *apiError) {
	keys, err := pbcodec.DecodeMGet(body, s.cfg.MaxMGet)
	switch {
	case errors.Is(err, pbcodec.ErrTooMany):
		return nil, badRequest("keys must hold 1 to " + strconv.Itoa(s.cfg.MaxMGet) + " keys")
	case err != nil:
		return nil, errProtoBody
	}
	return keys, nil
}

// protoOps decodes a protobuf batch into batchOps. A batch over MaxBatch,
// or with an op that holds no known operation, is refused whole.
func (s *Server) protoOps(body []byte) ([]batchOp, *apiError) {
	in, err := pbcodec.DecodeBatch(body, s.cfg.MaxBatch)
	switch {
	case errors.Is(err, pbcodec.ErrTooMany):
		return nil, s.checkBatchLen(s.cfg.MaxBatch + 1)
	case err != nil:
		return nil, errProtoBody
	}
	if e := s.checkBatchLen(len(in)); e != nil {
		return nil, e
	}
	ops := make([]batchOp, len(in))
	for i := range in {
		o := &in[i]
		if o.Kind == 0 {
			return nil, badRequest("ops[" + strconv.Itoa(i) + "]: no known operation")
		}
		ops[i] = batchOp{kind: opKind(o.Kind), name: o.Key, keys: o.Keys, value: o.Value,
			ttl: o.TTL, hasTTL: o.HasTTL, nx: o.NX, xx: o.XX, by: o.By}
	}
	return ops, nil
}

// mgetValues is an mget result seen as pbcodec.Values; a missing key is a
// Value with its key and Found unset.
type mgetValues opResult

// Len returns the number of keys.
func (m *mgetValues) Len() int { return len(m.values) }

// At returns the value of key i.
func (m *mgetValues) At(i int) pbcodec.Value {
	v := m.values[i]
	if !found(v) {
		return pbcodec.Value{Key: m.keys[i]}
	}
	return pbcodec.Value{Key: m.keys[i], Value: v.Str, Found: true}
}

// appendProto appends the protobuf body of a successful single-operation
// route: Value, PutResponse, DeleteResponse, IncrResponse,
// PublishResponse or MGetResponse.
func (res *opResult) appendProto(dst []byte) []byte {
	switch res.kind {
	case opGet:
		return pbcodec.AppendValue(dst, pbcodec.Value{Key: res.name, Value: res.value, Found: true})
	case opPut:
		return pbcodec.AppendPutResponse(dst)
	case opDelete, opIncr, opPublish:
		return pbcodec.AppendCount(dst, res.n)
	case opMGet:
		return pbcodec.AppendMGet(dst, (*mgetValues)(res))
	}
	return dst
}

// appendProtoResult appends res as one OpResult of a BatchResponse.
func (res *opResult) appendProtoResult(dst []byte) []byte {
	r := pbcodec.Result{Status: uint32(res.status), Op: pbcodec.OpKind(res.kind)}
	switch {
	case res.err != nil:
		r.Code, r.Message = res.err.code, res.err.msg
	case res.kind == opGet:
		r.Value = pbcodec.Value{Key: res.name, Value: res.value, Found: true}
	case res.kind == opMGet:
		r.Values = (*mgetValues)(res)
	default:
		r.N = res.n
	}
	return pbcodec.AppendResult(dst, &r)
}
