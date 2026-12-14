// Hand-written JSON for batch results: appended to one pooled buffer
// without reflection or a value per op. The bytes match what
// encoding/json writes for the same shapes, HTML escaping included.

package api

import (
	"encoding/base64"
	"strconv"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// appendJSONString appends s as a JSON string, escaped as encoding/json
// escapes it by default: quotes, backslashes and control characters, the
// HTML characters <, > and &, and U+2028 and U+2029. Invalid UTF-8 becomes
// U+FFFD.
func appendJSONString[T string | []byte](dst []byte, s T) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch b {
			case '"', '\\':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(string(s[i:min(i+utf8.UTFMax, len(s))]))
		switch {
		case r == utf8.RuneError && size == 1:
			dst = append(dst, s[start:i]...)
			dst = append(dst, `�`...)
		case r == ' ' || r == ' ':
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', hexDigits[r&0xF])
		default:
			i += size
			continue
		}
		i += size
		start = i
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

// appendValueJSON appends the fields of a valueJSON, without braces: the
// value as text when it is valid UTF-8, else as standard base64.
func appendValueJSON(dst []byte, key string, v []byte) []byte {
	dst = append(dst, `"key":`...)
	dst = appendJSONString(dst, key)
	dst = append(dst, `,"value":`...)
	if utf8.Valid(v) {
		dst = appendJSONString(dst, v)
		return append(dst, `,"encoding":"utf8"`...)
	}
	dst = append(dst, '"')
	dst = base64.StdEncoding.AppendEncode(dst, v)
	return append(dst, `","encoding":"base64"`...)
}

// appendJSON appends res as one element of a batch's "results": the body
// its route would answer, with "status" first.
func (res *opResult) appendJSON(dst []byte) []byte {
	dst = append(dst, `{"status":`...)
	dst = strconv.AppendInt(dst, int64(res.status), 10)
	if res.err != nil {
		dst = append(dst, `,"error":{"code":`...)
		dst = appendJSONString(dst, res.err.code)
		dst = append(dst, `,"message":`...)
		dst = appendJSONString(dst, res.err.msg)
		return append(dst, "}}"...)
	}
	switch res.kind {
	case opGet:
		dst = append(dst, ',')
		dst = appendValueJSON(dst, res.name, res.value)
	case opPut:
		dst = append(dst, `,"stored":true`...)
	case opDelete:
		dst = append(dst, `,"deleted":`...)
		dst = strconv.AppendInt(dst, res.n, 10)
	case opIncr:
		dst = append(dst, `,"value":`...)
		dst = strconv.AppendInt(dst, res.n, 10)
	case opPublish:
		dst = append(dst, `,"receivers":`...)
		dst = strconv.AppendInt(dst, res.n, 10)
	case opMGet:
		dst = append(dst, `,"values":[`...)
		for i, v := range res.values {
			if i > 0 {
				dst = append(dst, ',')
			}
			if !found(v) {
				dst = append(dst, "null"...)
				continue
			}
			dst = append(dst, '{')
			dst = appendValueJSON(dst, res.keys[i], v.Str)
			dst = append(dst, '}')
		}
		dst = append(dst, ']')
	}
	return append(dst, '}')
}
