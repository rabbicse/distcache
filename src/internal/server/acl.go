// ACL users on the server (Redis 8.4 acl.c): the user registry, the
// permissions each connection carries, the check on the command path, the
// ACL log, and loading users from the configuration and the aclfile.
//
// A connection holds two atomic pointers: userRef, the user it is
// authenticated as, and perms, that user's rules, or nil when the user may run
// everything (allcommands, allkeys and allchannels in its root selector). The
// command path loads perms and only calls into the acl package when it is not
// nil, so the default user costs one load and one predictable branch per
// command. ACL SETUSER, DELUSER and LOAD publish new users and update the
// perms of every affected connection while holding aclState.mu for writing;
// AUTH, HELLO AUTH and RESET read the registry under the read lock, so a
// connection never keeps permissions older than the last change.
//
// Lock order: configSetMu, then aclState.mu, then clientsMu or the pub/sub
// hub's lock. Nothing that holds a shard lock takes aclState.mu.

package server

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// aclHandle is one entry of the user registry. Connections point at the
// handle, so ACL SETUSER can replace the user it holds while the connections
// stay attached to the same name.
type aclHandle struct {
	name string
	user atomic.Pointer[acl.User]
	// cred changes, to a value unique to the server, whenever the user's
	// passwords, nopass or on/off state change, so the web console can end
	// sessions that logged in with the old credentials (Credentials).
	cred atomic.Uint64
}

// aclState is the user registry and the ACL counters of a server.
type aclState struct {
	// mu guards users, def's replacement and derived, and serialises every
	// change of a connection's perms with the change of its user.
	mu    sync.RWMutex
	table *acl.Table
	users map[string]*aclHandle
	def   *aclHandle
	// derived holds, by user name, the users the server built or changed
	// from a configured password (requirepass for default,
	// DISTCACHE_USERNAME). CONFIG REWRITE and ACL SAVE write what the
	// record says instead (see aclPersistLocked), so a secret from the
	// environment, the command line, a secret file or generation never lands
	// in the config file or the aclfile.
	derived map[string]derivedUser
	log     acl.Log
	// authRequired is set while the default user is off or has a password,
	// so a new connection must authenticate (Redis's authRequired).
	authRequired atomic.Bool
	// defaultNoPass is the default user's nopass flag, which protected
	// mode and the one-argument AUTH look at.
	defaultNoPass atomic.Bool
	// Denials by reason (acl_access_denied_*). Like Redis they survive
	// CONFIG RESETSTAT. Failed AUTH is Server.aclDeniedAuth.
	deniedCmd, deniedKey, deniedChannel atomic.Int64
	// denyAll is the perms of a connection whose user was deleted or lost a
	// channel it subscribed to: nothing but the no_auth commands, until the
	// connection closes.
	denyAll *acl.User
	// credSeq hands out aclHandle.cred values.
	credSeq atomic.Uint64
	// closing holds the connections revoked while mu is held for writing;
	// aclUnlock closes them once mu is released.
	closing []net.Conn
}

// derivedUser records a user the server built or changed from a configured
// password.
type derivedUser struct {
	// desc is the user's ACL LIST form as built; a different form means ACL
	// SETUSER changed it since.
	desc string
	// saved is what CONFIG REWRITE and ACL SAVE write while the user is
	// unchanged: its definition from the aclfile or a user line, or nil to
	// leave it out.
	saved *acl.User
	// hash is the SHA-256 of the configured password, which a changed user
	// is written without; empty when the password is not secret to the
	// files (requirepass from the config file).
	hash string
	// owned marks a user the server recreates at every load from a secret it
	// must not write (an environment, argument, secret file or generated
	// password, or the DISTCACHE_USERNAME setup): ACL SAVE leaves it out
	// while unchanged. A default user that only carries a requirepass from
	// the config file or CONFIG SET is not owned, so ACL SAVE writes it, as
	// Redis writes every user.
	owned bool
}

// errACLOpen refuses a change that would let other hosts connect as the
// default user without a password (DistCache's startup rule, which Redis
// does not have).
const errACLOpen = "ERR this change would let clients from other hosts connect as the default user without a " +
	"password; set allow-no-auth yes at startup, enable protected mode or bind to loopback to allow it"

// aclEnv returns what user rules are applied against.
func (s *Server) aclEnv() acl.Env {
	return acl.Env{Table: s.acl.table, AllChannels: s.cfg.ACLPubsubAllChannels.Load()}
}

// permsOf returns what a connection authenticated as u stores in perms: nil
// for a user no check can deny, else u.
func permsOf(u *acl.User) *acl.User {
	if u.Unrestricted() {
		return nil
	}
	return u
}

// buildACL builds the ACL command table from the command specs, every one
// under its original name (a renamed command keeps its ACL identity, and
// one renamed away is still known to ACL rules and ACL CAT), and creates the
// default user. Commands Redis 8.4 does not have get categories and key
// specs derived from their flags and key positions; module commands follow
// the built-ins, with the categories their module gives them.
func (s *Server) buildACL(specs []commandSpec) {
	sorted := append([]commandSpec(nil), specs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	t := acl.NewTable()
	byName := map[string]*acl.Command{}
	for _, sp := range sorted {
		if byName[sp.name] != nil {
			continue
		}
		def, fallback := aclDef(sp)
		byName[sp.name] = t.Add(sp.name, def, fallback)
	}
	for _, reg := range moduleRegs {
		for _, mc := range reg.commands {
			if byName[mc.Name] == nil {
				def, fallback := aclModuleDef(mc)
				byName[mc.Name] = t.Add(mc.Name, def, fallback)
			}
		}
	}
	for _, cmd := range s.commands {
		cmd.acl = byName[cmd.Name]
	}
	st := &aclState{table: t, users: map[string]*aclHandle{}, derived: map[string]derivedUser{}}
	s.acl = st
	env := s.aclEnv()
	st.denyAll = acl.NewUser(env, "default")
	st.def = &aclHandle{name: "default"}
	st.users["default"] = st.def
	s.aclPublishLocked(st.def, acl.NewDefaultUser(env), nil)
	if s.cfg.Username() == "" {
		s.syncDefaultPasswordLocked()
	} else {
		s.disableDefaultUserLocked()
	}
}

// aclDef describes a command Redis 8.4 does not have: implicit categories
// from its flags (Redis's setImplicitACLCategories) plus its group when that
// names a category, and a range key spec from its key positions, or the
// KeysFunc for movable keys. Writes need write access to their keys, other
// commands read access.
func aclDef(sp commandSpec) (acl.Def, func([][]byte) []int) {
	f := parseFlags(sp.flags)
	cats := acl.CategoryByName(sp.group)
	if f&FlagWrite != 0 {
		cats |= acl.CatWrite
	}
	if f&FlagReadonly != 0 && sp.group != "scripting" {
		cats |= acl.CatRead
	}
	if f&FlagAdmin != 0 {
		cats |= acl.CatAdmin | acl.CatDangerous
	}
	if f&FlagPubSub != 0 {
		cats |= acl.CatPubSub
	}
	if f&FlagFast != 0 {
		cats |= acl.CatFast
	} else {
		cats |= acl.CatSlow
	}
	if f&FlagBlocking != 0 {
		cats |= acl.CatBlocking
	}
	def := acl.Def{Arity: sp.arity, Categories: cats, NoAuth: f&FlagNoAuth != 0}
	return aclKeyDef(def, f, sp.first, sp.last, sp.step, sp.keys)
}

// aclModuleDef describes a module command: the categories of its ACL string
// only (Redis adds no implicit ones to module commands) and keys as aclDef
// gives them. RedisModule_SetCommandInfo key specs carry only RO or RW, which
// Redis's key check turns into no read or write requirement at all, so a
// user with %R~ patterns could write through BF.ADD; DistCache asks write
// commands for read and write access and the others for read access, as for
// a module that sets no command info.
func aclModuleDef(mc moduleCommand) (acl.Def, func([][]byte) []int) {
	var cats uint64
	for _, name := range strings.Fields(mc.ACL) {
		cats |= acl.CategoryByName(name)
	}
	def := acl.Def{Arity: mc.Arity, Categories: cats}
	return aclKeyDef(def, parseFlags(mc.Flags), mc.First, mc.Last, mc.Step, mc.Keys)
}

// aclKeyDef completes def with the keys of a command Redis 8.4 does not have,
// from its flags f and key positions: a range key spec, or the KeysFunc for
// movable keys, and the fallback that finds the positions when a spec
// cannot. Writes need read and write access to their keys, other commands
// read access.
func aclKeyDef(def acl.Def, f Flag, first, last, step int, keys KeysFunc) (acl.Def, func([][]byte) []int) {
	keyFlags := acl.KeyRO | acl.KeyAccess
	if f&FlagWrite != 0 {
		keyFlags = acl.KeyRW | acl.KeyAccess | acl.KeyUpdate
	}
	tmp := &Command{First: first, Last: last, Step: step, Keys: keys}
	fallback := func(args [][]byte) []int {
		pos, _ := tmp.KeyPositions(args)
		return pos
	}
	def.SpecErrorFlags = keyFlags
	switch {
	case keys != nil:
		def.MovableKeys = true
		def.FallbackFlags = keyFlags
	case first > 0:
		if last >= 0 {
			last -= first
		}
		def.KeySpecs = []acl.KeySpec{{Flags: keyFlags, BeginIndex: first, Find: acl.FindRange,
			LastKey: last, KeyStep: step}}
	}
	return def, fallback
}

// aclPublishLocked makes nu the user of h and brings every connection
// authenticated as h up to date. When nu lost channels that h's user had, the
// subscribers that are no longer allowed are disconnected, as Redis's
// ACLKillPubsubClientsIfNeeded does. current is the connection running the
// change (it is closed after its reply), or nil. The caller holds s.acl.mu
// for writing.
func (s *Server) aclPublishLocked(h *aclHandle, nu *acl.User, current *Client) {
	prev := h.user.Load()
	h.user.Store(nu)
	s.bumpCredLocked(h, prev, nu)
	if h == s.acl.def {
		s.acl.authRequired.Store(!nu.NoPass() || !nu.Enabled())
		s.acl.defaultNoPass.Store(nu.NoPass())
	}
	p := permsOf(nu)
	s.forEachClient(func(c *Client) {
		if c.userRef.Load() == h && !c.revoked.Load() {
			c.perms.Store(p)
		}
	})
	if prev == nil {
		return
	}
	if allowed, revoked := acl.ChannelsRevoked(nu, prev); revoked {
		s.killSubscribersLocked(map[*aclHandle][]string{h: allowed}, current)
	}
}

// forEachClient calls fn for every network connection and in-process
// session.
func (s *Server) forEachClient(fn func(c *Client)) {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for _, c := range s.clients {
		fn(c)
	}
	for c := range s.sessions {
		fn(c)
	}
}

// killSubscribersLocked disconnects the subscribers authenticated as a
// handle in allowed whose channels or patterns are not all permitted by that
// handle's channel list (ACLShouldKillPubsubClient). The caller holds
// s.acl.mu for writing.
func (s *Server) killSubscribersLocked(allowed map[*aclHandle][]string, current *Client) {
	victims := map[*Client]bool{}
	h := s.pubsub
	h.mu.RLock()
	scan := func(m map[string]map[*Client]struct{}, isPattern bool) {
		for name, set := range m {
			for c := range set {
				list, ok := allowed[c.userRef.Load()]
				if ok && !victims[c] && !acl.ChannelAllowedByList(list, name, isPattern) {
					victims[c] = true
				}
			}
		}
	}
	scan(h.channels, false)
	scan(h.patterns, true)
	scan(h.shard, false)
	h.mu.RUnlock()
	for c := range victims {
		s.revokeClient(c, current)
	}
}

// revokeClient deauthenticates c and closes it, as Redis's
// deauthenticateAndCloseClient: it becomes the default user without any
// permission, and closes after its reply when it is the connection running
// the change, at once otherwise: by aclUnlock, which the caller must use to
// release s.acl.mu, held for writing.
func (s *Server) revokeClient(c, current *Client) {
	c.revoked.Store(true)
	c.perms.Store(s.acl.denyAll)
	c.userRef.Store(s.acl.def)
	if c == current {
		c.closeAfterReply = true
		return
	}
	if c.conn != nil {
		s.acl.closing = append(s.acl.closing, c.conn)
	}
}

// aclUnlock releases s.acl.mu held for writing, then closes the connections
// revoked under it. A close can be slow (a TLS close_notify to a stalled
// peer waits for its write deadline), and every new connection, AUTH and
// RESET takes acl.mu; the revoked connections can run nothing meanwhile.
func (s *Server) aclUnlock() {
	closing := s.acl.closing
	s.acl.closing = nil
	s.acl.mu.Unlock()
	for _, c := range closing {
		_ = c.Close() // best-effort: the client loop ends on the read error
	}
}

// attachDefault makes c a connection of the default user: authenticated
// unless the default user requires a password. It holds the read lock
// so a concurrent change of the default user cannot be missed; register,
// when not nil, adds c to the client list inside the same critical section.
func (s *Server) attachDefault(c *Client, register func()) {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	c.userRef.Store(s.acl.def)
	c.perms.Store(permsOf(s.acl.def.user.Load()))
	if register != nil {
		register()
	}
}

// resetAuth is RESET's clientSetDefaultAuth: the default user, authenticated
// only when it needs no password. A revoked connection stays revoked.
func (s *Server) resetAuth(c *Client) {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	c.authed = !s.acl.authRequired.Load()
	if c.revoked.Load() {
		return
	}
	c.userRef.Store(s.acl.def)
	c.perms.Store(permsOf(s.acl.def.user.Load()))
}

// authenticate checks name and pass and, when they match an enabled user,
// makes c a connection of that user (checkPasswordBasedAuth). The hash is
// computed for unknown users too, so the reply time does not tell which
// users exist.
func (s *Server) authenticate(c *Client, name, pass string) bool {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	h := s.acl.users[name]
	if h == nil || c.revoked.Load() {
		_ = acl.HashPassword(pass)
		return false
	}
	u := h.user.Load()
	if !u.CheckPassword(pass) {
		return false
	}
	c.userRef.Store(h)
	c.perms.Store(permsOf(u))
	c.authed = true
	return true
}

// AuthRequired reports whether a new connection must authenticate: the
// default user is off or has a password. Without ACL users this is whether
// requirepass is set, which is the default user's password.
func (s *Server) AuthRequired() bool { return s.acl.authRequired.Load() }

// CheckCredentials reports whether AUTH name pass would succeed: name is an
// enabled user and pass is one of its passwords, or it has nopass
// (ACLCheckUserCredentials). The web console logs in through it, so the
// console accepts exactly the credentials AUTH does. Like AUTH, it hashes
// pass for an unknown user too.
func (s *Server) CheckCredentials(name, pass string) bool {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	h := s.acl.users[name]
	if h == nil {
		_ = acl.HashPassword(pass)
		return false
	}
	return h.user.Load().CheckPassword(pass)
}

// bumpCredLocked gives h a new credential value when nu authenticates
// differently from prev (passwords, nopass, on/off) or h is new. The caller
// holds s.acl.mu for writing.
func (s *Server) bumpCredLocked(h *aclHandle, prev, nu *acl.User) {
	if prev == nil || prev.Enabled() != nu.Enabled() || prev.NoPass() != nu.NoPass() ||
		!slices.Equal(prev.Passwords(), nu.Passwords()) {
		h.cred.Store(s.acl.credSeq.Add(1))
	}
}

// Credentials returns a value that changes whenever the passwords, nopass
// or on/off state of the user called name change, or the user is deleted
// and created again; ok is false when there is no such user. The web
// console records it at login and ends the session when it changes, since
// a session cookie outlives a connection, which Redis lets keep its user.
func (s *Server) Credentials(name string) (gen uint64, ok bool) {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	h := s.acl.users[name]
	if h == nil {
		return 0, false
	}
	return h.cred.Load(), true
}

// NewSessionAs is NewSession authenticated as the user called name, for a
// console login whose credentials CheckCredentials accepted. When that user
// no longer exists the session is revoked, as a connection of a deleted
// user is: it may run no command (see Session.Revoked).
func (s *Server) NewSessionAs(name string) *Session {
	ss := s.NewSession()
	if name == "" || name == "default" {
		return ss
	}
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	if h := s.acl.users[name]; h != nil {
		ss.c.userRef.Store(h)
		ss.c.perms.Store(permsOf(h.user.Load()))
	} else {
		ss.c.revoked.Store(true)
		ss.c.perms.Store(s.acl.denyAll)
	}
	return ss
}

// Revoked reports whether the session lost its user: the user was deleted,
// or the session was subscribed to a channel its user may no longer use. A
// network connection is closed then; a session stays open but can run no
// command, so its owner should close it and log out or open a new one.
func (ss *Session) Revoked() bool { return ss.c.revoked.Load() }

// authDenied records a failed AUTH or HELLO AUTH: the AUTH throttle, the
// acl_access_denied_auth counter and an ACL LOG entry whose object is the
// command name as the client sent it.
func (s *Server) authDenied(c *Ctx, user string) {
	s.authFailed(c.client, user)
	ctxKind := acl.CtxToplevel
	if c.inMulti {
		ctxKind = acl.CtxMulti
	}
	s.aclLog(c.client, acl.DeniedAuth, ctxKind, string(c.Args[0]), user)
}

// userName returns the name of the user c is authenticated as.
func (c *Client) userName() string {
	if h := c.userRef.Load(); h != nil {
		return h.name
	}
	return "default"
}

// aclDenied runs the permission check of processCommand for a connection
// with restricted perms u. On a denial it logs it, answers NOPERM, flags an
// open transaction and returns true. A command refused inside MULTI for
// no_multi is left to that check, which Redis runs first.
func (s *Server) aclDenied(c *Client, u *acl.User, cmd *Command, args [][]byte, w *resp.Writer) bool {
	if c.multi != nil && cmd.Has(FlagNoMulti) && !cmd.Has(FlagTxControl) {
		return false
	}
	ac := aclCommandOf(cmd, args)
	r, idx := u.Check(ac, args)
	if r == acl.OK {
		return false
	}
	ctxKind := acl.CtxToplevel
	if c.multi != nil {
		ctxKind = acl.CtxMulti
	}
	s.aclLogDenial(c, r, ctxKind, ac, args, idx, u.Name())
	s.stats.errorReplies.Add(1)
	cmd.Rejected.Add(1)
	w.WriteError("NOPERM " + acl.ErrorMessage(r, u.Name(), ac, string(args[idx]), false))
	if c.multi != nil {
		c.multi.dirty = true
	}
	return true
}

// aclCommandOf returns the ACL view of what args invoke: the subcommand of a
// container command, or the command itself. An unknown subcommand is checked
// as its container command (Redis rejects it before the ACL check; here the
// handler does, so the stricter container rule applies first).
func aclCommandOf(cmd *Command, args [][]byte) *acl.Command {
	if r := cmd.acl.Resolve(args); r != nil {
		return r
	}
	return cmd.acl
}

// aclCheck reports the denial of cmd for perms u (nil allows everything),
// with the argument index at fault.
func aclCheck(u *acl.User, cmd *Command, args [][]byte) (acl.Result, int, *acl.Command) {
	if u == nil {
		return acl.OK, 0, nil
	}
	ac := aclCommandOf(cmd, args)
	r, idx := u.Check(ac, args)
	return r, idx, ac
}

// hasFullReadAccess reports whether the client running c may read every key
// through a selector that allows the command itself
// (ACLUserCheckCmdWithUnrestrictedKeyAccess with CMD_KEY_ACCESS). A client
// without perms (the default user, the master link, AOF loading) may.
func (c *Ctx) hasFullReadAccess() bool {
	if c.client == nil {
		return true
	}
	u := c.client.perms.Load()
	if u == nil {
		return true
	}
	return u.CheckUnrestrictedKeys(aclCommandOf(c.Cmd, c.Args), c.Args, acl.PermRead)
}

// aclLogDenial counts a command denial and adds it to the ACL log
// (addACLLogEntry): the object is the command's full name, or the key or
// channel at fault.
func (s *Server) aclLogDenial(c *Client, r acl.Result, ctxKind int, ac *acl.Command, args [][]byte, idx int, user string) {
	object := ac.FullName
	switch r {
	case acl.DeniedKey:
		s.acl.deniedKey.Add(1)
		object = string(args[idx])
	case acl.DeniedChannel:
		s.acl.deniedChannel.Add(1)
		object = string(args[idx])
	default:
		s.acl.deniedCmd.Add(1)
	}
	s.aclLog(c, r, ctxKind, object, user)
}

// aclLog adds an entry to the ACL log, with the client's CLIENT LIST line.
func (s *Server) aclLog(c *Client, r acl.Result, ctxKind int, object, user string) {
	limit := s.cfg.ACLLogMaxLen.Load()
	info := ""
	if limit > 0 && c != nil {
		info = c.info()
	}
	s.acl.log.Add(r, ctxKind, object, user, info, time.Now().UnixMilli(), int(min(limit, int64(^uint(0)>>1))))
}

// syncDefaultPasswordLocked applies requirepass to the default user, as
// Redis's ACLUpdateDefaultUserPassword: resetpass, then the password, or
// nopass when there is none. The caller holds s.acl.mu for writing (or runs
// before the server is shared).
func (s *Server) syncDefaultPasswordLocked() {
	rules := []string{"resetpass", "nopass"}
	if pw := s.cfg.RequirePass(); pw != "" {
		rules = []string{"resetpass", ">" + pw}
	}
	cur := s.acl.def.user.Load()
	nu, err := cur.ApplyRules(s.aclEnv(), rules)
	if err != nil {
		return // resetpass, nopass and >pw never fail
	}
	s.aclPublishLocked(s.acl.def, nu, nil)
	h := s.secretPasswordHash()
	switch {
	case s.aclDefaultIsBuiltin(nu):
		s.acl.derived["default"] = derivedUser{desc: nu.Describe(), hash: h, owned: h != ""}
	case h != "":
		// A customised default user with a secret password (generated, or
		// from the environment): the files get its definition without that
		// password, the one recorded earlier when it is unchanged since.
		saved := cur
		if d, ok := s.acl.derived["default"]; ok && d.saved != nil && d.desc == cur.Describe() {
			saved = d.saved
		}
		s.acl.derived["default"] = derivedUser{desc: nu.Describe(), saved: saved, hash: h, owned: true}
	default:
		delete(s.acl.derived, "default")
	}
}

// secretPasswordHash returns the SHA-256 of requirepass when the files must
// not hold it: it came from the environment, the command line, a secret
// file or generation (CONFIG SET and the config file are already in the
// files' trust). Empty otherwise.
func (s *Server) secretPasswordHash() string {
	pw := s.cfg.RequirePass()
	switch s.cfg.RequirePassSource() {
	case config.SourceConfigFile, config.SourceRuntime, config.SourceDefault:
		return ""
	}
	if pw == "" {
		return ""
	}
	return acl.HashPassword(pw)
}

// aclDefaultIsBuiltin reports whether u is the built-in default user with
// at most a password changed: then CONFIG REWRITE can leave it out, since
// requirepass recreates it.
func (s *Server) aclDefaultIsBuiltin(u *acl.User) bool {
	b := acl.NewDefaultUser(s.aclEnv())
	nb, err := b.ApplyRules(s.aclEnv(), []string{"resetpass"})
	if err != nil {
		return false
	}
	nu, err := u.ApplyRules(s.aclEnv(), []string{"resetpass"})
	return err == nil && nu.Describe() == nb.Describe()
}

// syncDefaultPassword is syncDefaultPasswordLocked for CONFIG SET
// requirepass and the generated password.
func (s *Server) syncDefaultPassword() {
	s.acl.mu.Lock()
	defer s.aclUnlock()
	s.syncDefaultPasswordLocked()
}

// disableDefaultUserLocked turns the default user off without a password,
// keeping its permissions for in-process sessions (the web console), when
// DISTCACHE_USERNAME gives the configured password to a named user.
func (s *Server) disableDefaultUserLocked() {
	nu, err := s.acl.def.user.Load().ApplyRules(s.aclEnv(), []string{"off", "resetpass"})
	if err != nil {
		return
	}
	s.aclPublishLocked(s.acl.def, nu, nil)
	s.acl.derived["default"] = derivedUser{desc: nu.Describe(), owned: true}
}

// loadACLAtStartup loads the "user" directives or the aclfile
// (ACLLoadUsersAtStartup), then applies the credentials of the environment
// and the command line over them (see aclOverlayLocked). Start calls it
// before prepareAuth, so the startup password rule sees the final default
// user.
func (s *Server) loadACLAtStartup() error {
	directives := s.cfg.UserDirectives()
	file := s.cfg.ACLFile()
	if file != "" && len(directives) > 0 {
		return errors.New("Configuring Redis with users defined in redis.conf and at the same setting an ACL file " +
			"path is invalid. This setup is very likely to lead to configuration errors and security holes, please " +
			"define either an ACL file or declare users directly in your redis.conf, but not both.")
	}
	if name := s.cfg.Username(); name != "" && s.cfg.RequirePass() == "" {
		return fmt.Errorf("DISTCACHE_USERNAME=%s needs a password: set DISTCACHE_PASSWORD, DISTCACHE_PASSWORD_FILE "+
			"or requirepass-file", name)
	}
	s.acl.mu.Lock()
	defer s.aclUnlock()
	defer s.warnNoPassUsersLocked(nil)
	if file != "" {
		if errs := s.aclLoadFileLocked(nil); errs != "" {
			return errors.New("Aborting startup because of ACL errors: " + errs)
		}
		return nil
	}
	env := s.aclEnv()
	next := map[string]*acl.User{}
	for _, d := range directives {
		name, rules := d[0], d[1:]
		if acl.HasSpaces(name) {
			return errors.New("Spaces not allowed in ACL usernames")
		}
		u, err := acl.FromConfig(env, name, rules)
		if err != nil {
			return errors.New(redactRuleError(err.Error()))
		}
		if !u.Enabled() {
			s.log.Info(fmt.Sprintf("The user '%s' is disabled (there is no 'on' modifier in the user description). "+
				"Make sure this is not a configuration error.", name))
		}
		next[name] = u
	}
	if len(next) == 0 && s.cfg.Username() == "" {
		return nil // the default user New built from requirepass stays
	}
	s.aclInstallLocked(next, nil)
	return nil
}

// aclOverlayLocked applies the credentials of the environment and the
// command line over next, the users of the aclfile or of the config file's
// user lines, following the precedence default < config file < environment
// < arguments, and returns the records of the users it built or changed:
//   - With DISTCACHE_USERNAME, the configured password replaces the
//     passwords of that user when next defines it, which keeps its rules;
//     otherwise the user is created with full access. A next without a
//     default user gets one that is off.
//   - Otherwise a requirepass from the environment or the command line
//     replaces the passwords of next's default user. A next without a default
//     user gets the built-in one with requirepass, wherever it came from.
//
// A configured password never reaches ACL SAVE or CONFIG REWRITE through
// these users (see aclPersistLocked). The caller holds s.acl.mu for writing.
func (s *Server) aclOverlayLocked(next map[string]*acl.User) map[string]derivedUser {
	env := s.aclEnv()
	derived := map[string]derivedUser{}
	pw := s.cfg.RequirePass()
	withPassword := func(u *acl.User) *acl.User {
		nu, err := u.ApplyRules(env, []string{"resetpass", ">" + pw})
		if err != nil {
			return u // resetpass and >pw never fail
		}
		return nu
	}
	if name := s.cfg.Username(); name != "" && pw != "" {
		hash := acl.HashPassword(pw)
		if fu := next[name]; fu != nil {
			nu := withPassword(fu)
			next[name] = nu
			derived[name] = derivedUser{desc: nu.Describe(), saved: fu, hash: hash}
			s.log.Info(fmt.Sprintf("DISTCACHE_USERNAME names user '%s', which the configuration defines; "+
				"the configured password replaces its passwords", name))
		} else {
			u, err := acl.NewUser(env, name).ApplyRules(env, []string{"on", ">" + pw, "~*", "&*", "+@all"})
			if err == nil {
				next[name] = u
				derived[name] = derivedUser{desc: u.Describe(), hash: hash, owned: true}
			}
		}
		if next["default"] == nil {
			def, err := acl.NewDefaultUser(env).ApplyRules(env, []string{"off", "resetpass"})
			if err == nil {
				next["default"] = def
				derived["default"] = derivedUser{desc: def.Describe(), owned: true}
			}
		}
		return derived
	}
	fd := next["default"]
	switch {
	case fd != nil && s.cfg.RequirePassOverridesUsers():
		nu := withPassword(fd)
		next["default"] = nu
		derived["default"] = derivedUser{desc: nu.Describe(), saved: fd, hash: acl.HashPassword(pw)}
	case fd == nil:
		def := acl.NewDefaultUser(env)
		if pw != "" {
			def = withPassword(def)
		}
		next["default"] = def
		h := s.secretPasswordHash()
		derived["default"] = derivedUser{desc: def.Describe(), hash: h, owned: h != ""}
	}
	return derived
}

// warnNoPassUsersLocked logs a warning for each enabled user other than
// default that has nopass, among names (every user when names is nil), while
// the server is bound to an address other hosts can reach. Any password
// authenticates as such a user, and neither the startup password rule nor
// protected mode covers it: both look at the default user only, as Redis's
// protected mode does. The caller holds s.acl.mu.
func (s *Server) warnNoPassUsersLocked(names []string) {
	if !exposedBind(s.cfg.Bind) {
		return
	}
	if names == nil {
		for n := range s.acl.users {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	for _, n := range names {
		h := s.acl.users[n]
		if n == "default" || h == nil {
			continue
		}
		if u := h.user.Load(); u.Enabled() && u.NoPass() {
			s.log.Warn(fmt.Sprintf("user '%s' has nopass and the server is reachable from other hosts: "+
				"any password authenticates as it; give it a password unless that is intended", n))
		}
	}
}

// redactRuleError rewrites a startup or ACL LOAD error so that each rule
// it quotes is shown only when it cannot hold a secret (acl.SafeRule): a
// password, a hash, a selector or an unknown word becomes "(redacted)".
func redactRuleError(msg string) string {
	for _, mark := range []string{"rule '", "modifier '", "operation '", "starting at '"} {
		for from := 0; ; {
			i := strings.Index(msg[from:], mark)
			if i < 0 {
				break
			}
			start := from + i + len(mark)
			end := quoteEnd(msg[start:])
			if end < 0 {
				break
			}
			safe := acl.SafeRule(msg[start : start+end])
			msg = msg[:start] + safe + msg[start+end:]
			from = start + len(safe) + 1
		}
	}
	return msg
}

// quoteEnd returns the index in s of the quote that closes a quoted rule: the
// first one followed by a space, a colon, a period or the end of s, since a
// rule (a selector) may itself contain quotes and spaces. -1 when none.
func quoteEnd(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != '\'' {
			continue
		}
		if i+1 == len(s) || s[i+1] == ' ' || s[i+1] == ':' || s[i+1] == '.' {
			return i
		}
	}
	return -1
}

// aclSetLocked makes u the user called name, creating its handle when new.
// The caller holds s.acl.mu for writing.
func (s *Server) aclSetLocked(name string, u *acl.User, current *Client) {
	h := s.acl.users[name]
	if h == nil {
		h = &aclHandle{name: name}
		s.acl.users[name] = h
	}
	s.aclPublishLocked(h, u, current)
}

// aclFilePath returns the aclfile path, relative to dir when not absolute.
func (s *Server) aclFilePath() string {
	f := s.cfg.ACLFile()
	if f == "" || filepath.IsAbs(f) {
		return f
	}
	return filepath.Join(s.cfg.Dir, f)
}

// aclLoadFileLocked replaces every user with the aclfile's, all or nothing
// (ACLLoadFromFile), then applies the credentials of the environment and
// the command line over them (aclOverlayLocked): a file without a default
// user gets the built-in default with requirepass (Redis drops requirepass
// here; DistCache keeps the configured password), and the user
// DISTCACHE_USERNAME names stays. It returns Redis's error text, or "". The
// caller holds s.acl.mu for writing.
func (s *Server) aclLoadFileLocked(current *Client) string {
	users, err := acl.LoadFile(s.aclEnv(), s.aclFilePath(), s.cfg.ACLFile())
	if err != nil {
		return redactRuleError(err.Error())
	}
	next := map[string]*acl.User{}
	for _, u := range users {
		next[u.Name()] = u
	}
	return s.aclInstallLocked(next, current)
}

// aclInstallLocked makes next, after aclOverlayLocked, the set of users. The
// default user keeps its identity. The connections of users that still
// exist move to the new definitions, and lose their connection if a channel
// they subscribe to is no longer allowed; the connections of removed users
// are closed. When current is not nil (ACL LOAD) a default user that would
// open a reachable server is refused with errACLOpen's text. The caller
// holds s.acl.mu for writing.
func (s *Server) aclInstallLocked(next map[string]*acl.User, current *Client) string {
	derived := s.aclOverlayLocked(next)
	def := next["default"]
	if current != nil && s.wouldOpen(func(v *authView) { v.hasPassword = !(def.Enabled() && def.NoPass()) }) {
		return strings.TrimPrefix(errACLOpen, "ERR ")
	}
	old := s.acl.users
	prevUsers := map[*aclHandle]*acl.User{}
	newUsers := map[string]*aclHandle{"default": s.acl.def}
	for name := range next {
		if name == "default" {
			continue
		}
		if h := old[name]; h != nil {
			newUsers[name] = h
		} else {
			newUsers[name] = &aclHandle{name: name}
		}
	}
	for _, h := range newUsers {
		prevUsers[h] = h.user.Load()
	}
	s.acl.users = newUsers
	s.acl.derived = derived
	allowed := map[*aclHandle][]string{}
	for name, h := range newUsers {
		nu := next[name]
		h.user.Store(nu)
		s.bumpCredLocked(h, prevUsers[h], nu)
		if prev := prevUsers[h]; prev != nil {
			if list, revoked := acl.ChannelsRevoked(nu, prev); revoked {
				allowed[h] = list
			}
		}
	}
	d := s.acl.def.user.Load()
	s.acl.authRequired.Store(!d.NoPass() || !d.Enabled())
	s.acl.defaultNoPass.Store(d.NoPass())
	var removed []*Client
	s.forEachClient(func(c *Client) {
		h := c.userRef.Load()
		if h == nil || c.revoked.Load() {
			return
		}
		if newUsers[h.name] != h {
			removed = append(removed, c)
			return
		}
		c.perms.Store(permsOf(h.user.Load()))
	})
	for _, c := range removed {
		s.revokeClient(c, current)
	}
	if len(allowed) > 0 {
		s.killSubscribersLocked(allowed, current)
	}
	return ""
}

// aclPersistLocked returns the form of u that ACL SAVE (save) or CONFIG
// REWRITE writes, or nil to leave it out: u itself, unless the server built
// or changed it from a configured password. While ACL SETUSER has not
// changed such a user, it is written as its definition from the file; when
// the server built it, REWRITE leaves it out (requirepass or the
// environment recreates it) and SAVE leaves it out only when it is owned.
// Once changed, it is written without the configured password. The caller
// holds s.acl.mu.
func (s *Server) aclPersistLocked(u *acl.User, save bool) *acl.User {
	d, ok := s.acl.derived[u.Name()]
	if !ok {
		return u
	}
	if d.desc == u.Describe() {
		if d.saved == nil && save && !d.owned {
			return u
		}
		return d.saved
	}
	if d.hash != "" {
		if nu, err := u.ApplyRules(s.aclEnv(), []string{"!" + d.hash}); err == nil {
			return nu
		}
	}
	return u
}

// aclUsersLocked returns every user, sorted by name. The caller holds
// s.acl.mu.
func (s *Server) aclUsersLocked() []*acl.User {
	names := make([]string, 0, len(s.acl.users))
	for n := range s.acl.users {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]*acl.User, len(names))
	for i, n := range names {
		out[i] = s.acl.users[n].user.Load()
	}
	return out
}

// aclSaveFile writes every user to the aclfile (ACLSaveToFile), as
// aclPersistLocked gives it, so no configured password from the
// environment, the command line or a secret file is written: a temp file
// in the same directory, synced, then renamed over the old one, so a crash
// leaves either file complete. The mode is 0600, since the file holds
// password hashes (Redis uses 0644 less the umask).
func (s *Server) aclSaveFile() error {
	s.acl.mu.RLock()
	var users []*acl.User
	for _, u := range s.aclUsersLocked() {
		if p := s.aclPersistLocked(u, true); p != nil {
			users = append(users, p)
		}
	}
	s.acl.mu.RUnlock()
	data := acl.FileContents(users)
	path := s.aclFilePath()
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, secretFileMode)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp) // best-effort: cleanup after failure
		return werr
	}
	return syncDir(filepath.Dir(path))
}

// aclRewriteUsers gives CONFIG REWRITE the "user" lines: every user as
// aclPersistLocked gives it; none (and the file's user lines dropped) when an aclfile holds
// the users, as Redis's rewriteConfigUserOption.
func (s *Server) aclRewriteUsers() ([]string, bool) {
	if s.cfg.ACLFile() != "" {
		return nil, false
	}
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	var lines []string
	for _, u := range s.aclUsersLocked() {
		if p := s.aclPersistLocked(u, false); p != nil {
			lines = append(lines, "user "+p.Name()+" "+p.Describe())
		}
	}
	return lines, true
}

// aclApplyConfig handles CONFIG SET of the ACL-related parameters.
func (s *Server) aclApplyConfig(name string) {
	switch name {
	case "requirepass":
		s.syncDefaultPassword()
		// acllog-max-len needs nothing: like Redis, the log is trimmed to the
		// new length when the next entry is added.
	}
}
