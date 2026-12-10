// Registry of module data types: the Redis 8 types that ship as modules in
// Redis (Bloom, Cuckoo, Count-min sketch, Top-K, t-digest, JSON, time series,
// vector sets). Built-in types keep their concrete cases in the type switches
// of keyspace.go and codec.go; a module value reaches the registry only in
// the default branch of those switches, so the built-in paths cost nothing
// extra. docs/internals/module-types.md explains how to add a type.

package storage

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
)

// ModuleValue is a value of a registered module data type. Every method is
// called with the shard lock of the key that holds the value.
type ModuleValue interface {
	// ModuleType returns the registered descriptor of the value's type.
	ModuleType() *ModuleType
	// MemUsage estimates the bytes the value occupies. It is called after
	// every write to the key (memory accounting, maxmemory), so it must be
	// cheap: O(1) or proportional to a small internal count, never to the
	// data size.
	MemUsage() int64
	// CloneModule returns a deep copy that shares no mutable memory with
	// the receiver (COPY, and the copy-on-write view of a running BGSAVE).
	CloneModule() ModuleValue
	// WriteEncoded streams the value's serialized form to w. The form must
	// be stable across versions: it is stored in snapshots, AOF preambles
	// and DUMP payloads, and sent to replicas. Start it with a format
	// version byte. The output must be deterministic (canonical): equal
	// values encode to equal bytes, every call, for clones and after a
	// decode round trip. DEBUG DIGEST hashes it, so never walk a Go map or
	// any other unordered structure without sorting first. Write in pieces
	// (a few MiB at most) rather than assembling the whole form first: the
	// point of the interface is that a large value needs no second copy.
	// Types whose size is known cheaply should also implement
	// SizedModuleValue.
	WriteEncoded(w io.Writer) error
}

// SizedModuleValue is implemented by module values that know the exact
// length of their WriteEncoded output without producing it. The snapshot
// format prefixes the value with its length, so a value without it costs one
// extra counting pass (EncodedSize).
type SizedModuleValue interface {
	ModuleValue
	// EncodedSize returns the exact number of bytes WriteEncoded writes.
	EncodedSize() int64
}

// countWriter counts the bytes written to it.
type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// EncodedSize returns the length of v's WriteEncoded output: O(1) for a
// SizedModuleValue, otherwise one pass that discards the bytes.
func EncodedSize(v ModuleValue) int64 {
	if s, ok := v.(SizedModuleValue); ok {
		return s.EncodedSize()
	}
	var c countWriter
	_ = v.WriteEncoded(&c)
	return c.n
}

// EncodeModule returns v's WriteEncoded output as one slice. It is for tests,
// small values and callers that need the whole form (DEBUG, digests of
// small types); the snapshot, AOF rewrite and replication paths stream.
func EncodeModule(v ModuleValue) ([]byte, error) {
	var b bytes.Buffer
	b.Grow(int(min(EncodedSize(v), 1<<30)))
	err := v.WriteEncoded(&b)
	return b.Bytes(), err
}

// DecodeModule decodes p, the output of WriteEncoded, with t's decoder.
func DecodeModule(t *ModuleType, p []byte) (ModuleValue, error) {
	return t.Decode(bytes.NewReader(p), int64(len(p)))
}

// ModuleType describes one module data type.
type ModuleType struct {
	// Tag is the type's snapshot/DUMP type byte: one of the Tag constants.
	Tag byte
	// Name is the TYPE reply, exactly as Redis reports it (Bloom:
	// "MBbloom--"). SCAN ... TYPE matches it case-insensitively.
	Name string
	// Encoding is the OBJECT ENCODING reply. Redis reports "raw" for every
	// module type; leave it empty to get that.
	Encoding string
	// Display is a short human label for the web console ("Bloom filter").
	Display string
	// InfoCommand, when set, is a read-only command taking the key as its
	// only argument whose reply describes the value (BF.INFO). The web
	// console shows that reply on the key page.
	InfoCommand string
	// CountCommand, when set, is a read-only command taking the key as its
	// only argument that replies with an integer element count (BF.CARD).
	// The web console shows it as the key's size.
	CountCommand string
	// Decode parses the output of WriteEncoded from r, which yields exactly
	// n bytes and then io.EOF; the decoder must consume all of them. It must
	// validate the input fully (it may come from an untrusted RESTORE
	// payload) and return an error rather than a value that breaks the
	// type's invariants or would allocate memory out of proportion to n.
	// Read into the value's own buffers (io.ReadFull) instead of collecting
	// the input in a slice first. For DUMP/RESTORE n is checked against the
	// payload size before Decode is called; for a snapshot stream it is the
	// length the file declares, so allocate lazily where a forged length
	// could ask for much more than the stream holds.
	Decode func(r io.Reader, n int64) (ModuleValue, error)
	// NoCopy makes COPY refuse the type's keys with "ERR not supported for
	// this module key", as Redis does for a module type without a copy
	// callback (vector sets). CloneModule is still used for BGSAVE.
	NoCopy bool
}

// DigestModuleValue is implemented by module values whose WriteEncoded form
// can differ between a master and its replica for the same content (the
// vector set's HNSW graph uses random levels). DEBUG DIGEST hashes
// WriteDigest's output instead, which must be deterministic for equal
// content however it was built.
type DigestModuleValue interface {
	ModuleValue
	// WriteDigest writes the value's content in a canonical form.
	WriteDigest(w io.Writer) error
}

// Codec type tags of the module data types. Each type owns one tag forever:
// a tag is written into every snapshot, AOF preamble and DUMP payload that
// holds a value of the type, so it can never be reused or renumbered. All
// planned types are assigned here, in one place, so types implemented in
// parallel never collide. Tags 0-5 are the built-in types (codec.go) and
// 0xFC-0xFF are stream opcodes; 0x18-0x3F stay free for future module types.
const (
	TagBloom      byte = 0x10 // Bloom filter, "MBbloom--"
	TagCuckoo     byte = 0x11 // Cuckoo filter, "MBbloomCF"
	TagCMS        byte = 0x12 // Count-min sketch, "CMSk-TYPE"
	TagTopK       byte = 0x13 // Top-K, "TopK-TYPE"
	TagTDigest    byte = 0x14 // t-digest, "TDIS-TYPE"
	TagJSON       byte = 0x15 // JSON, "ReJSON-RL"
	TagTimeSeries byte = 0x16 // time series, "TSDB-TYPE"
	TagVectorSet  byte = 0x17 // vector set, "vectorset"

	// firstModuleTag and lastModuleTag bound the tags RegisterModuleType
	// accepts.
	firstModuleTag byte = 0x10
	lastModuleTag  byte = 0x3F
)

// moduleTypes is the registry. It is filled by package init functions and
// read-only afterwards, so lookups need no lock; mu only orders concurrent
// registrations (init functions of different packages run sequentially, but
// tests may register from parallel goroutines).
var (
	moduleMu    sync.Mutex
	moduleByTag [256]*ModuleType
	moduleList  []*ModuleType
)

// RegisterModuleType adds t to the registry. Call it from an init function of
// the package that implements the type. It panics on a tag outside the
// module range, a tag or name already registered, a missing Name or Decode:
// those are programming errors that must fail at startup.
func RegisterModuleType(t *ModuleType) {
	if t == nil || t.Name == "" || t.Decode == nil {
		panic("storage: RegisterModuleType needs a Name and a Decode function")
	}
	if t.Tag < firstModuleTag || t.Tag > lastModuleTag {
		panic(fmt.Sprintf("storage: module type %q has tag %#x outside %#x-%#x", t.Name, t.Tag, firstModuleTag, lastModuleTag))
	}
	moduleMu.Lock()
	defer moduleMu.Unlock()
	if old := moduleByTag[t.Tag]; old != nil {
		panic(fmt.Sprintf("storage: module type %q reuses tag %#x of %q", t.Name, t.Tag, old.Name))
	}
	for _, o := range moduleList {
		if strings.EqualFold(o.Name, t.Name) {
			panic(fmt.Sprintf("storage: module type name %q registered twice", t.Name))
		}
	}
	if t.Encoding == "" {
		t.Encoding = "raw"
	}
	moduleByTag[t.Tag] = t
	moduleList = append(moduleList, t)
}

// ModuleTypeByTag returns the registered type with codec tag tag, or nil.
func ModuleTypeByTag(tag byte) *ModuleType { return moduleByTag[tag] }

// ModuleTypeByName returns the registered type whose TYPE name equals name
// ignoring case, as Redis's SCAN TYPE does, or nil.
func ModuleTypeByName(name string) *ModuleType {
	for _, t := range moduleList {
		if strings.EqualFold(t.Name, name) {
			return t
		}
	}
	return nil
}

// ModuleTypes returns the registered types in registration order. The slice
// must not be modified.
func ModuleTypes() []*ModuleType { return moduleList }

// IsModuleTag reports whether tag lies in the module type range.
func IsModuleTag(tag byte) bool { return tag >= firstModuleTag && tag <= lastModuleTag }
