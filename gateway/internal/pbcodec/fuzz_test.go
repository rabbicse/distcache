// Fuzz target of the request decoders. Run it on the Linux test host, not
// as part of go test:
//
//	cd gateway && go test -run '^$' -fuzz '^FuzzDecode$' -fuzztime 60s ./internal/pbcodec

package pbcodec

import "testing"

// FuzzDecode feeds arbitrary bytes to every request decoder. None may
// panic, and a batch that decodes must decode the same after it is encoded
// again with AppendOp.
func FuzzDecode(f *testing.F) {
	var batch []byte
	for _, op := range sampleOps() {
		batch = AppendOp(batch, &op)
	}
	f.Add(batch)
	f.Add(AppendPayload(nil, []byte("value")))
	f.Add(AppendMGetRequest(nil, []string{"a", "b"}))
	f.Add([]byte{0x0a, 0x04, 0x22, 0x02, 0x10, 0x05})
	f.Add([]byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Add([]byte{0x0b, 0x0c})
	f.Fuzz(func(t *testing.T, in []byte) {
		_, _ = DecodePayload(in)
		_, _ = DecodeMGet(in, 1000)
		ops, err := DecodeBatch(in, 1000)
		if err != nil {
			return
		}
		var again []byte
		for i := range ops {
			again = AppendOp(again, &ops[i])
		}
		ops2, err := DecodeBatch(again, 1000)
		if err != nil {
			t.Fatalf("re-encoded batch does not decode: %v", err)
		}
		if !equalOps(ops, ops2) {
			t.Fatalf("round trip changed the ops:\n%+v\n%+v", ops, ops2)
		}
	})
}
