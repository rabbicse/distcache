// A fake module with server-wide state, for the tests of the module state
// registry (module_state.go). It behaves like a miniature search module:
// FAKE.CREATE defines an "index", definitions are persisted as auxiliary
// records, FLUSHDB and FLUSHALL drop them all and SWAPDB keeps them.

package server

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// FakeModule is the fake module's state on one server.
type FakeModule struct {
	mu   sync.Mutex
	defs []string
	// saveErr, when set, makes SaveAux fail.
	saveErr error
	// docs mirrors the keyspace from the KeyChanged calls.
	docs map[fakeDoc]string
	// lateAux records that LoadAux ran after keys had been reported.
	lateAux bool
}

// fakeDoc names one key.
type fakeDoc struct {
	db  int
	key string
}

// fakeModules maps a server's data directory to the fake it must use, so
// that only the tests that ask for the fake get it.
var fakeModules sync.Map

// EnableFakeModule makes a server created with data directory dir use a new
// FakeModule, which it returns.
func EnableFakeModule(dir string) *FakeModule {
	f := &FakeModule{}
	fakeModules.Store(dir, f)
	return f
}

func init() {
	registerModuleState("fake", func(s *Server) moduleState {
		if f, ok := fakeModules.Load(s.cfg.Dir); ok {
			return f.(*FakeModule)
		}
		return nil
	})
}

// Reset drops everything before a load.
func (f *FakeModule) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defs, f.docs = nil, nil
}

// FlushDB drops every definition, whatever the database, as search does, and
// the documents of the flushed database.
func (f *FakeModule) FlushDB(db int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defs = nil
	for d := range f.docs {
		if db < 0 || d.db == db {
			delete(f.docs, d)
		}
	}
}

// SwapDB leaves the definitions alone and moves the documents.
func (f *FakeModule) SwapDB(a, b int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	docs := make(map[fakeDoc]string, len(f.docs))
	for d, v := range f.docs {
		switch d.db {
		case a:
			d.db = b
		case b:
			d.db = a
		}
		docs[d] = v
	}
	f.docs = docs
}

// KeyChanged updates the mirror.
func (f *FakeModule) KeyChanged(db int, key string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if value == nil {
		delete(f.docs, fakeDoc{db, key})
		return
	}
	if f.docs == nil {
		f.docs = map[fakeDoc]string{}
	}
	f.docs[fakeDoc{db, key}] = fingerprint(value)
}

// fingerprint describes a value: the content of strings and hashes, the type
// of anything else.
func fingerprint(v any) string {
	switch x := v.(type) {
	case []byte:
		return "string:" + string(x)
	case *ds.Hash:
		var fields []string
		x.ForEach(math.MinInt64, func(f string, val []byte) bool {
			fields = append(fields, f+"="+string(val))
			return true
		})
		slices.Sort(fields)
		return "hash:" + strings.Join(fields, ",")
	}
	return storage.TypeName(v)
}

// Docs returns the mirrored keys as "db/key" to fingerprint.
func (f *FakeModule) Docs() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.docs))
	for d, v := range f.docs {
		out[strconv.Itoa(d.db)+"/"+d.key] = v
	}
	return out
}

// AuxLoadedLate reports whether a load restored the definitions after keys.
func (f *FakeModule) AuxLoadedLate() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lateAux
}

// ActualDocs returns what Docs should return, read from the keyspace.
func (s *Server) ActualDocs() map[string]string {
	s.keyspace.LockAll(false)
	defer s.keyspace.UnlockAll(false)
	out := map[string]string{}
	for i := 0; i < s.keyspace.NumShards(); i++ {
		for db := 0; db < s.keyspace.NumDB; db++ {
			s.keyspace.ForEachInShard(i, db, func(key string, e *storage.Entry) bool {
				out[strconv.Itoa(db)+"/"+key] = fingerprint(e.Value)
				return true
			})
		}
	}
	return out
}

// SaveAux encodes the definitions, or nil when there are none.
func (f *FakeModule) SaveAux() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	if len(f.defs) == 0 {
		return nil, nil
	}
	return []byte("1" + strings.Join(f.defs, ",")), nil
}

// LoadAux restores what SaveAux wrote.
func (f *FakeModule) LoadAux(p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(p) < 1 || p[0] != '1' {
		return errors.New("fake: unknown format")
	}
	f.defs = strings.Split(string(p[1:]), ",")
	f.lateAux = f.lateAux || len(f.docs) > 0
	return nil
}

// Defs returns the definitions, sorted.
func (f *FakeModule) Defs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(slices.Values(f.defs))
}

// SetSaveErr makes later SaveAux calls fail with err.
func (f *FakeModule) SetSaveErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveErr = err
}

// RegisterFakeCommands adds FAKE.CREATE name to s. A command that changes
// module state is a lockall write, so it is ordered against snapshots and
// the propagation stream. Call it before any client connects.
func (s *Server) RegisterFakeCommands() {
	s.addCommand(commandSpec{"fake.create", 2, "write lockall", 0, 0, 0, "test", func(c *Ctx) {
		f := moduleStateOf[*FakeModule](c.server, "fake")
		f.mu.Lock()
		f.defs = append(f.defs, c.Arg(1))
		f.mu.Unlock()
		c.Dirty(1)
		c.W.WriteOK()
	}, nil}, nil, nil)
}

// RollbackModuleStateForTest saves the module state, runs fn with every shard
// locked under an undo log, and rolls both back, as a YES-mode Lua debugging
// session does.
func (s *Server) RollbackModuleStateForTest(fn func()) error {
	s.keyspace.HoldSnapshots()
	defer s.keyspace.ReleaseSnapshots()
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	saved, err := s.saveModuleAux()
	if err != nil {
		return err
	}
	if err := s.keyspace.BeginUndo(); err != nil {
		return err
	}
	fn()
	s.keyspace.EndUndo(true)
	s.restoreModuleStates(saved)
	return nil
}
