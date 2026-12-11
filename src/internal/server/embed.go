// Hooks that run a Server as an in-process mirror of another server: a
// program that follows a master like a replica (distcache-sync) loads the
// full sync with LoadMirror, applies the command stream with ApplyReplicated
// and reads the data back through NewReadSession. distcache-server never
// calls any of this.

package server

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// mirrorLink is a mirror's side of its master link.
type mirrorLink struct {
	mu sync.Mutex // guards client and everything a command changes in it
	// client runs the stream's commands; it holds the selected database and
	// the open transaction.
	client *Client
}

// mirrorLinks maps each *Server made by NewMirror to its *mirrorLink. It is
// kept here rather than in Server so an ordinary server carries nothing for
// mirrors. Entries are never removed: a program makes one mirror and keeps it.
var mirrorLinks sync.Map

// NewMirror returns a server that mirrors a master's data. It is New without
// Start: nothing listens, no background work runs and nothing is persisted,
// so it needs no Shutdown.
//
// It is a replica, and expires data as one does. A key past its expiry stays
// until the master's stream deletes it. A hash field past its expiry is gone
// by the mirror's own clock, because the master never sends its removal.
//
// Read it with NewReadSession: a session from NewSession cannot write
// either, but it does not see keys past their expiry.
//
// cfg.Databases must be at least the master's, or LoadMirror fails.
func NewMirror(cfg *config.Config, log *slog.Logger) *Server {
	s := New(cfg, log)
	s.replication.replicaMode.Store(true)
	mirrorLinks.Store(s, &mirrorLink{client: s.newMirrorClient()})
	return s
}

// MirrorSession is an in-process client that reads a mirror's data as its
// master link sees it: keys past their expiry that the master has not deleted
// yet are still there. Like Session, it is not safe for concurrent use.
type MirrorSession struct {
	ss *Session
}

// NewReadSession returns a read-only session on database 0 of a server made
// by NewMirror. Call Close when done.
func (s *Server) NewReadSession() *MirrorSession {
	ss := s.NewSession()
	// The flag makes reads ignore key expiry. It also lifts the replica's
	// refusal of writes, so Exec refuses them itself.
	ss.c.isMaster = true
	return &MirrorSession{ss: ss}
}

// Exec runs one command and returns its reply, as Session.Exec does. Only
// SELECT and read-only commands run; anything else, scripts included, gets a
// READONLY error reply.
func (m *MirrorSession) Exec(args ...string) (resp.Value, error) {
	if len(args) > 0 && !mirrorReadable(m.ss.s.lookupCommand([]byte(args[0]))) {
		return resp.Value{Type: '-', Str: []byte(errReadonly)}, nil
	}
	return m.ss.Exec(args...)
}

// Close releases the session. It is idempotent.
func (m *MirrorSession) Close() { m.ss.Close() }

// mirrorReadable reports whether a MirrorSession may run cmd, which is nil
// for an unknown command. PFCOUNT is refused for its may-replicate flag: on a
// master link it stores its cached count in the key. Scripts are refused
// because the commands they call would run as the master's.
func mirrorReadable(cmd *Command) bool {
	if cmd == nil {
		return false
	}
	if cmd.Name == "select" {
		return true
	}
	return cmd.Has(FlagReadonly) && !cmd.Has(FlagWrite|FlagMayReplicate) && cmd.Group != "scripting"
}

// newMirrorClient returns a client that runs commands as the master link
// does (see newMasterClient): authenticated, flagged isMaster, on database 0,
// with a reply writer that only buffers. It has no connection.
func (s *Server) newMirrorClient() *Client {
	c := &Client{s: s, isMaster: true, proto: 2, unblockCh: make(chan int, 1), created: time.Now(), authed: true}
	c.writer = resp.NewWriter(nil, 2)
	c.name.Store("")
	c.libName.Store("")
	c.libVer.Store("")
	c.setLastCmd("")
	return c
}

// mirrorLink returns the master link of a server made by NewMirror.
func (s *Server) mirrorLink() (*mirrorLink, error) {
	v, ok := mirrorLinks.Load(s)
	if !ok {
		return nil, errors.New("server: not a mirror (see NewMirror)")
	}
	return v.(*mirrorLink), nil
}

// LoadMirror replaces the mirror's data with the snapshot in r, the payload
// of a full sync, and starts the command stream afresh: database 0, no open
// transaction. It reads no further than the end of the snapshot from r. A key
// in a database the mirror does not have is an error. On an error the mirror
// is left empty. Sessions may read while it runs; they
// wait until the load is done.
func (s *Server) LoadMirror(r *bufio.Reader) error {
	l, err := s.mirrorLink()
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.client = s.newMirrorClient()
	s.keyspace.HoldSnapshots()
	defer s.keyspace.ReleaseSnapshots()
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	// Runs before the shard locks are released.
	defer func() {
		s.watches.touchDB(-1)
		s.trackFlush()
		s.blocker.signalAll()
	}()
	s.keyspace.FlushAll()
	if err := s.loadMirrorSnapshot(r); err != nil {
		s.keyspace.FlushAll()
		s.resetModuleStates()
		return fmt.Errorf("loading mirror snapshot: %w", err)
	}
	return nil
}

// loadMirrorSnapshot is loadSnapshot, except that a key in a database the
// server does not have fails the load instead of being skipped. The caller
// holds all shard locks.
func (s *Server) loadMirrorSnapshot(r *bufio.Reader) error {
	s.resetModuleStates()
	return storage.DecodeWithAux(r, func(db int, key string, v any, exp int64) error {
		if db < 0 || db >= s.keyspace.NumDB {
			return fmt.Errorf("the snapshot has a key in database %d, the mirror has %d databases", db, s.keyspace.NumDB)
		}
		s.loadKey(db, key, v, exp)
		return nil
	}, s.loadAux)
}

// ApplyReplicated runs one command of the master's stream as the master link
// would: SELECT and MULTI carry over to later calls, writes are accepted,
// and PING and REPLCONF are ignored. It returns an error when the reply, or
// any reply inside EXEC's, is an error; the mirror then no longer matches
// its master. The mirror may keep references to args and change their bytes
// later, so the caller must not use them after the call.
func (s *Server) ApplyReplicated(args [][]byte) error {
	l, err := s.mirrorLink()
	if err != nil {
		return err
	}
	if len(args) == 0 || bytes.EqualFold(args[0], bPing) || bytes.EqualFold(args[0], bReplconf) {
		return nil
	}
	// Copied before the command runs, which may change the bytes of args.
	name := truncate(string(args[0]), 128)
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.client.writer
	defer w.Reset()
	s.processCommand(l.client, args)
	if msg := replyError(w.Bytes()); msg != "" {
		return fmt.Errorf("applying '%s': %s", name, msg)
	}
	return nil
}

// replyError returns the message of the first error in a RESP2 reply: the
// reply itself, or an element of it when it is an array, as EXEC's is. It
// returns "" when there is none.
func replyError(reply []byte) string {
	if len(reply) == 0 || (reply[0] != '-' && reply[0] != '*') {
		return ""
	}
	r := resp.NewReader(bytes.NewReader(reply), 4096)
	r.MaxBulkLen = resp.Unlimited
	r.MaxMultiBulk = resp.Unlimited
	v, err := r.ReadValue()
	if err != nil {
		return "unreadable reply: " + err.Error()
	}
	if v.Type == '-' {
		return string(v.Str)
	}
	for _, e := range v.Elems {
		if e.Type == '-' {
			return string(e.Str)
		}
	}
	return ""
}

// commandTable is the server CommandKeys looks commands up in, built on its
// first call.
var commandTable struct {
	once sync.Once
	s    *Server
}

// CommandKeys returns the keys args names, from the command table's key
// positions and KeysFuncs. ok is false when the command is unknown or has the
// wrong number of arguments; a command without keys gives none and true.
func CommandKeys(args [][]byte) (keys []string, ok bool) {
	if len(args) == 0 {
		return nil, false
	}
	commandTable.once.Do(func() {
		cfg := config.Default()
		cfg.Shards, cfg.Databases = 1, 1
		commandTable.s = New(cfg, nil)
	})
	cmd := commandTable.s.lookupCommand(args[0])
	if cmd == nil || (cmd.Arity > 0 && len(args) != cmd.Arity) || (cmd.Arity < 0 && len(args) < -cmd.Arity) {
		return nil, false
	}
	pos, _ := cmd.KeyPositions(args)
	for _, p := range pos {
		if p < len(args) {
			keys = append(keys, string(args[p]))
		}
	}
	return keys, true
}
