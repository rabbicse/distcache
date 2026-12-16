// Non-blocking request parsing for an event loop: parse a request only when
// it is complete in the buffer, and read from the source once at a time.

package resp

import (
	"bufio"
	"bytes"
)

// TryResult is the outcome of TryReadCommand.
type TryResult int

const (
	// TryOK means a request was parsed and consumed.
	TryOK TryResult = iota
	// TryMore means the buffer holds nothing or the start of a well-formed
	// request that fits the buffer: read more input and try again.
	TryMore
	// TrySlow means the buffered input needs ReadCommand: an inline or empty
	// request, a protocol error, a request over a limit, or one larger than
	// the buffer. Nothing was consumed.
	TrySlow
)

// headerSlack is how long an unterminated length line may get before it is
// treated as malformed rather than incomplete.
const headerSlack = 32

// TryReadCommand parses one request if it is complete in the read buffer,
// without reading from the source. With TryOK the arguments are as
// ReadCommand returns them; otherwise nothing is consumed and the result
// says whether to read more (TryMore) or to hand the input to ReadCommand
// (TrySlow). It grows a growing Reader's buffer as ReadCommand does.
func (r *Reader) TryReadCommand() ([][]byte, TryResult) {
	if r.growing != nil && r.growing.full {
		r.grow()
	}
	if r.br.Buffered() == 0 {
		return nil, TryMore
	}
	args, ok := r.readBuffered()
	if ok {
		return args, TryOK
	}
	if cap(args) > 0 && cap(args) <= maxRecycledArgs {
		r.spareArgs = args[:0]
	}
	if r.incomplete() && r.br.Buffered() < r.br.Size() {
		return nil, TryMore
	}
	return nil, TrySlow
}

// incomplete reports whether the buffered bytes are the start of a
// multibulk request readBuffered would accept once the rest arrives: every
// complete line so far is well formed and within the limits, and the input
// simply ends early.
func (r *Reader) incomplete() bool {
	buf, _ := r.br.Peek(r.br.Buffered())
	if len(buf) == 0 || buf[0] != '*' {
		return false
	}
	n, pos, ok := lineInt(buf, 1)
	if !ok {
		return unterminated(buf, 1)
	}
	if n <= 0 || n > r.MaxMultiBulk || (r.Unauthenticated && n > unauthMultiBulk) {
		return false
	}
	for range n {
		if pos >= len(buf) {
			return true
		}
		if buf[pos] != '$' {
			return false
		}
		l, p, ok := lineInt(buf, pos+1)
		if !ok {
			return unterminated(buf, pos+1)
		}
		if l < 0 || l > r.MaxBulkLen || l > maxPrealloc || (r.Unauthenticated && l > unauthBulkLen) {
			return false
		}
		end := p + int(l)
		if end+2 > len(buf) {
			return true
		}
		pos = end + 2
	}
	return false // complete, yet readBuffered refused it
}

// unterminated reports whether the line starting at buf[start] has no
// newline yet and is still short enough to be a length line.
func unterminated(buf []byte, start int) bool {
	return start <= len(buf) && bytes.IndexByte(buf[start:], '\n') < 0 && len(buf)-start < headerSlack
}

// FillOnce reads from the source once into the free part of the buffer and
// returns the source's error, if any (a non-blocking source returns its
// would-block error). It returns bufio.ErrBufferFull when the buffer has no
// room. A growing Reader's buffer is grown first if a read filled it.
func (r *Reader) FillOnce() error {
	_, err := r.Fill()
	return err
}

// Fill is FillOnce that also reports whether the read came back short: it
// returned fewer bytes than the buffer had room for. A short read from a
// stream socket took everything that had arrived, so an event loop watching
// the socket level-triggered can wait for it again instead of reading once
// more only to be told it would block. A short read is a hint, never a
// promise: input that arrives after it makes the socket readable again.
func (r *Reader) Fill() (short bool, err error) {
	if r.growing != nil && r.growing.full {
		r.grow()
	}
	n := r.br.Buffered()
	room := r.br.Size() - n
	if room <= 0 {
		return false, bufio.ErrBufferFull
	}
	_, err = r.br.Peek(n + 1)
	return r.br.Buffered()-n < room, err
}
