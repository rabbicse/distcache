// Looking ahead in the read buffer for a request that repeats the last one.

package resp

import "bytes"

// Repeats reports whether the read buffer starts with a request whose first
// two arguments are name and key, byte for byte, and whose argument count
// satisfies arity (exactly arity if positive, at least -arity if negative).
// It consumes nothing and does not check that the request is complete.
func (r *Reader) Repeats(name, key []byte, arity int) bool {
	if r.br.Buffered() == 0 {
		return false
	}
	buf, _ := r.br.Peek(r.br.Buffered())
	_, _, _, ok := matchRepeat(buf, name, key, arity)
	return ok
}

// matchRepeat is Repeats on buf. It also returns the request's argument count,
// where key starts and where the argument after it would.
func matchRepeat(buf, name, key []byte, arity int) (n int64, keyAt, next int, ok bool) {
	if len(buf) == 0 || buf[0] != '*' {
		return 0, 0, 0, false
	}
	n, pos, ok := lineInt(buf, 1)
	if !ok || n < 2 || (arity > 0 && n != int64(arity)) || (arity < 0 && n < int64(-arity)) {
		return 0, 0, 0, false
	}
	for _, want := range [2][]byte{name, key} {
		if pos >= len(buf) || buf[pos] != '$' {
			return 0, 0, 0, false
		}
		l, p, ok := lineInt(buf, pos+1)
		if !ok || l != int64(len(want)) || len(want)+2 > len(buf)-p || !bytes.Equal(buf[p:p+len(want)], want) {
			return 0, 0, 0, false
		}
		keyAt, pos = p, p+len(want)+2
	}
	return n, keyAt, pos, true
}

// NextRepeat consumes and returns the next request if Repeats holds for it and
// it is already complete in the read buffer. Otherwise it consumes nothing. It
// never reads from the connection.
func (r *Reader) NextRepeat(name, key []byte, arity int) ([][]byte, bool) {
	if r.br.Buffered() == 0 {
		return nil, false
	}
	buf, _ := r.br.Peek(r.br.Buffered())
	n, keyAt, pos, ok := matchRepeat(buf, name, key, arity)
	// The limits readBuffered applies; each further argument takes at least
	// 6 bytes.
	longest := int64(max(len(name), len(key)))
	if !ok || n > r.MaxMultiBulk || longest > r.MaxBulkLen || longest > maxPrealloc ||
		(r.Unauthenticated && (n > unauthMultiBulk || longest > unauthBulkLen)) ||
		n-2 > int64(len(buf)-pos)/6 {
		return nil, false
	}
	args := make([][]byte, 2, min(n, maxElemPrealloc))
	args[0], args[1] = name, buf[keyAt:keyAt+len(key):keyAt+len(key)]
	args, ok = r.finishBuffered(buf, args, pos, n-2)
	if !ok {
		return nil, false
	}
	return args, true
}
