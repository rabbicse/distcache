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
	if buf[0] != '*' {
		return false
	}
	n, pos, ok := lineInt(buf, 1)
	if !ok || n < 2 || (arity > 0 && n != int64(arity)) || (arity < 0 && n < int64(-arity)) {
		return false
	}
	for _, want := range [2][]byte{name, key} {
		if pos >= len(buf) || buf[pos] != '$' {
			return false
		}
		l, p, ok := lineInt(buf, pos+1)
		if !ok || l != int64(len(want)) || len(want)+2 > len(buf)-p || !bytes.Equal(buf[p:p+len(want)], want) {
			return false
		}
		pos = p + len(want) + 2
	}
	return true
}

// NextRepeat consumes and returns the next request if Repeats holds for it and
// it is already complete in the read buffer. Otherwise it consumes nothing. It
// never reads from the connection.
func (r *Reader) NextRepeat(name, key []byte, arity int) ([][]byte, bool) {
	if !r.Repeats(name, key, arity) {
		return nil, false
	}
	args, ok := r.readBuffered()
	if !ok {
		return nil, false
	}
	return args, true
}
