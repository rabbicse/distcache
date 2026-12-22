// Connection and server commands: PING, AUTH, HELLO, CLIENT, CONFIG, INFO, DEBUG ...

package server

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/gcfloor"
	"github.com/rabbicse/distcache/src/internal/storage"
)

func cmdPing(c *Ctx) {
	if len(c.Args) > 2 {
		c.WrongArgs()
		return
	}
	if c.client != nil && c.client.inPubSub() && c.W.Proto < 3 {
		c.W.WriteArrayLen(2)
		c.W.WriteBulkString("pong")
		if len(c.Args) == 2 {
			c.W.WriteBulk(c.Args[1])
		} else {
			c.W.WriteBulkString("")
		}
		return
	}
	if len(c.Args) == 2 {
		c.W.WriteBulk(c.Args[1])
		return
	}
	c.W.WriteSimple("PONG")
}

func cmdEcho(c *Ctx) { c.W.WriteBulk(c.Args[1]) }

func cmdQuit(c *Ctx) {
	c.W.WriteOK()
	if c.client != nil {
		c.client.closeAfterReply = true
	}
}

func cmdReset(c *Ctx) {
	cl := c.client
	cl.multi = nil
	cl.multiLen.Store(-1)
	c.server.watches.unwatchAll(cl)
	c.server.pubsub.unsubscribeAll(cl)
	c.server.removeMonitor(cl)
	cl.isMonitor = false
	cl.setFixedClass(config.ClassNormal)
	cl.db = 0
	cl.dbAtomic.Store(0)
	cl.proto = 2
	cl.respVer.Store(2)
	cl.writer.Proto = 2
	c.W.Proto = 2
	c.server.trackDisable(cl)
	cl.name.Store("")
	cl.replyMode = replyOn
	cl.noEvict = false
	cl.noTouch = false
	c.server.setCompressionMode(cl, compressionDefault)
	cl.asking, cl.askingCmd, cl.readonly = false, false, false
	c.server.resetAuth(cl)
	c.W.WriteSimple("RESET")
}

// cmdAuth is AUTH [username] password. A wrong password is counted in INFO
// and the AUTH throttle; the pacing itself happens in the client loop.
func cmdAuth(c *Ctx) {
	if len(c.Args) > 3 {
		c.SyntaxErr()
		return
	}
	user, pass := "default", c.Arg(1)
	if len(c.Args) == 3 {
		user, pass = c.Arg(1), c.Arg(2)
	}
	if len(c.Args) == 2 && c.server.acl.defaultNoPass.Load() {
		c.Err("ERR AUTH <password> called without any password configured for the default user. Are you sure your configuration is correct?")
		return
	}
	if !c.server.authenticate(c.client, user, pass) {
		c.server.authDenied(c, user)
		c.Err("WRONGPASS invalid username-password pair or user is disabled.")
		return
	}
	c.W.WriteOK()
}

// cmdHello is HELLO [protover [AUTH username password] [SETNAME name]]. A
// wrong AUTH password is counted like AUTH's.
func cmdHello(c *Ctx) {
	cl := c.client
	proto := cl.proto
	i := 1
	if len(c.Args) > 1 {
		n, ok := parseInt(c.Args[1])
		if !ok {
			c.Err("ERR Protocol version is not an integer or out of range")
			return
		}
		if n < 2 || n > 3 {
			c.Err("NOPROTO unsupported protocol version")
			return
		}
		proto = int(n)
		i = 2
	}
	var name string
	nameSet := false
	for ; i < len(c.Args); i++ {
		left := len(c.Args) - i - 1
		switch {
		case c.Is(i, "auth") && left >= 2:
			if !c.server.authenticate(cl, c.Arg(i+1), c.Arg(i+2)) {
				c.server.authDenied(c, c.Arg(i+1))
				c.Err("WRONGPASS invalid username-password pair or user is disabled.")
				return
			}
			i += 2
		case c.Is(i, "setname") && left >= 1:
			if !validClientName(c.Args[i+1]) {
				c.Err("ERR Client names cannot contain spaces, newlines or special characters.")
				return
			}
			name = c.Arg(i + 1)
			nameSet = true
			i++
		default:
			c.Err("ERR Syntax error in HELLO option '" + c.Arg(i) + "'")
			return
		}
	}
	if !cl.authed && c.server.acl.authRequired.Load() {
		c.Err("NOAUTH HELLO must be called with the client already authenticated, otherwise the HELLO <proto> AUTH <user> <pass> option can be used to authenticate the client and select the RESP protocol version at the same time")
		return
	}
	if nameSet {
		cl.name.Store(name)
	}
	cl.proto = proto
	cl.respVer.Store(int32(proto))
	cl.writer.Proto = proto
	c.W.Proto = proto
	role := "master"
	if c.server.replication.isReplica() {
		role = "replica"
	}
	c.W.WriteMapLen(7)
	c.W.WriteBulkString("server")
	c.W.WriteBulkString("redis")
	c.W.WriteBulkString("version")
	c.W.WriteBulkString(RedisVersion)
	c.W.WriteBulkString("proto")
	c.W.WriteInt(int64(proto))
	c.W.WriteBulkString("id")
	c.W.WriteInt(cl.id)
	c.W.WriteBulkString("mode")
	c.W.WriteBulkString(c.server.serverMode())
	c.W.WriteBulkString("role")
	c.W.WriteBulkString(role)
	c.W.WriteBulkString("modules")
	c.server.writeModuleList(c)
}

func validClientName(b []byte) bool {
	for _, ch := range b {
		if ch < '!' || ch > '~' {
			return false
		}
	}
	return true
}

func cmdClient(c *Ctx) {
	s := c.server
	cl := c.client
	sub := strings.ToLower(c.Arg(1))
	switch sub {
	case "id":
		c.W.WriteInt(cl.id)
	case "getname":
		if len(c.Args) != 2 {
			c.WrongSubArgs()
			return
		}
		n := cl.name.Load().(string)
		if n == "" {
			c.W.WriteNull()
		} else {
			c.W.WriteBulkString(n)
		}
	case "setname":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		if !validClientName(c.Args[2]) {
			c.Err("ERR Client names cannot contain spaces, newlines or special characters.")
			return
		}
		cl.name.Store(c.Arg(2))
		c.W.WriteOK()
	case "setinfo":
		if len(c.Args) != 4 {
			c.WrongSubArgs()
			return
		}
		switch {
		case c.Is(2, "lib-name"):
			if !validClientName(c.Args[3]) {
				c.Err("ERR lib-name cannot contain spaces, newlines or special characters.")
				return
			}
			cl.libName.Store(c.Arg(3))
		case c.Is(2, "lib-ver"):
			if !validClientName(c.Args[3]) {
				c.Err("ERR lib-ver cannot contain spaces, newlines or special characters.")
				return
			}
			cl.libVer.Store(c.Arg(3))
		default:
			c.Err("ERR Unrecognized option '" + c.Arg(2) + "'")
			return
		}
		c.W.WriteOK()
	case "info":
		c.W.WriteVerbatim(cl.info()+"\n", "txt")
	case "list":
		var typ string
		var ids map[int64]bool
		for i := 2; i < len(c.Args); i++ {
			switch {
			case c.Is(i, "type") && i+1 < len(c.Args):
				typ = strings.ToLower(c.Arg(i + 1))
				switch typ {
				case "normal", "master", "replica", "slave", "pubsub":
				default:
					c.Err("ERR Unknown client type '" + c.Arg(i+1) + "'")
					return
				}
				i++
			case c.Is(i, "id") && i+1 < len(c.Args):
				ids = map[int64]bool{}
				for j := i + 1; j < len(c.Args); j++ {
					n, ok := parseInt(c.Args[j])
					if !ok || n <= 0 {
						c.Err("ERR Invalid client ID")
						return
					}
					ids[n] = true
				}
				i = len(c.Args)
			default:
				c.SyntaxErr()
				return
			}
		}
		var b strings.Builder
		for _, o := range s.sortedClients() {
			if ids != nil && !ids[o.id] {
				continue
			}
			if typ != "" && clientType(o) != typ && !(typ == "slave" && clientType(o) == "replica") {
				continue
			}
			b.WriteString(o.info())
			b.WriteByte('\n')
		}
		c.W.WriteVerbatim(b.String(), "txt")
	case "kill":
		clientKill(c)
	case "pause":
		if len(c.Args) < 3 || len(c.Args) > 4 {
			c.WrongSubArgs()
			return
		}
		ms, ok := parseInt(c.Args[2])
		if !ok || ms < 0 {
			c.Err("ERR timeout is not an integer or out of range")
			return
		}
		all := true
		if len(c.Args) == 4 {
			switch {
			case c.Is(3, "write"):
				all = false
			case c.Is(3, "all"):
			default:
				c.Err("ERR CLIENT PAUSE mode must be WRITE or ALL")
				return
			}
		}
		s.pauseAll.Store(all)
		s.pauseEnd.Store(time.Now().UnixMilli() + ms)
		c.W.WriteOK()
	case "unpause":
		s.pauseEnd.Store(0)
		c.W.WriteOK()
	case "reply":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		switch {
		case c.Is(2, "on"):
			cl.replyMode = replyOn
			c.W.WriteOK()
		case c.Is(2, "off"):
			cl.replyMode = replyOff
		case c.Is(2, "skip"):
			cl.replyMode = replySkipNext
		default:
			c.SyntaxErr()
		}
	case "no-evict", "no-touch":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		on := c.Is(2, "on")
		if !on && !c.Is(2, "off") {
			c.SyntaxErr()
			return
		}
		if sub == "no-evict" {
			cl.noEvict = on
		} else {
			cl.noTouch = on
		}
		c.W.WriteOK()
	case "unblock":
		if len(c.Args) < 3 || len(c.Args) > 4 {
			c.WrongSubArgs()
			return
		}
		id, ok := parseInt(c.Args[2])
		if !ok {
			c.Err(errNotInt)
			return
		}
		how := blockUnblockTimeout
		if len(c.Args) == 4 {
			switch {
			case c.Is(3, "timeout"):
			case c.Is(3, "error"):
				how = blockUnblockErr
			default:
				c.Err("ERR CLIENT UNBLOCK reason should be TIMEOUT or ERROR")
				return
			}
		}
		s.clientsMu.RLock()
		target := s.clients[id]
		s.clientsMu.RUnlock()
		if target == nil || !target.blockedNow.Load() {
			c.W.WriteInt(0)
			return
		}
		select {
		case target.unblockCh <- how:
			c.W.WriteInt(1)
		default:
			c.W.WriteInt(0)
		}
	case "getredir":
		if len(c.Args) != 2 {
			c.WrongSubArgs()
			return
		}
		c.W.WriteInt(cl.trackRedirectShown())
	case "tracking":
		if len(c.Args) < 3 {
			c.WrongSubArgs()
			return
		}
		cmdClientTracking(c)
	case "caching":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		cmdClientCaching(c)
	case "compression":
		cmdClientCompression(c)
	case "trackinginfo":
		if len(c.Args) != 2 {
			c.WrongSubArgs()
			return
		}
		cmdClientTrackingInfo(c)
	case "help":
		c.writeHelp("CLIENT", []string{
			"CACHING (YES|NO)", "    Enable/disable tracking of the keys for next command in OPTIN/OPTOUT modes.",
			"GETREDIR", "    Return the client ID we are redirecting to when tracking is enabled.",
			"GETNAME", "    Return the name of the current connection.",
			"ID", "    Return the ID of the current connection.",
			"INFO", "    Return information about the current client connection.",
			"KILL <ip:port>", "    Kill connection made from <ip:port>.",
			"KILL <option> <value> [<option> <value> [...]]", "    Kill connections. Options are: ID, ADDR, LADDR, TYPE, USER, SKIPME, MAXAGE",
			"LIST [options ...]", "    Return information about client connections.",
			"UNPAUSE", "    Stop the current client pause, resuming traffic.",
			"PAUSE <timeout> [WRITE|ALL]", "    Suspend all, or just write, clients for <timeout> milliseconds.",
			"REPLY (ON|OFF|SKIP)", "    Control the replies sent to the current connection.",
			"SETNAME <name>", "    Assign the name <name> to the current connection.",
			"SETINFO <option> <value>", "    Set client meta attr. Options are: LIB-NAME, LIB-VER.",
			"UNBLOCK <clientid> [TIMEOUT|ERROR]", "    Unblock the specified blocked client.",
			"TRACKING (ON|OFF) [REDIRECT <id>] [BCAST] [PREFIX <prefix> [...]]",
			"         [OPTIN] [OPTOUT] [NOLOOP]",
			"    Control server assisted client side caching.",
			"TRACKINGINFO", "    Report tracking status for the current connection.",
			"NO-EVICT (ON|OFF)", "    Protect the current client connection from eviction.",
			"NO-TOUCH (ON|OFF)", "    Will not touch LRU/LFU stats when this mode is on.",
			"COMPRESSION (ON|OFF|DEFAULT)", "    Compress large string values this connection writes (ON), never (OFF),",
			"    or as the server settings say (DEFAULT). DistCache value compression.",
		})
	default:
		c.UnknownSub()
	}
}

func clientType(c *Client) string {
	switch {
	case c.isMaster:
		return "master"
	case c.isReplica:
		return "replica"
	case c.inPubSub():
		return "pubsub"
	}
	return "normal"
}

func (s *Server) sortedClients() []*Client {
	s.clientsMu.RLock()
	out := make([]*Client, 0, len(s.clients))
	for _, c := range s.clients {
		out = append(out, c)
	}
	s.clientsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

func clientKill(c *Ctx) {
	s := c.server
	if len(c.Args) == 3 {
		addr := c.Arg(2)
		for _, o := range s.sortedClients() {
			if o.addr == addr {
				_ = o.conn.Close() // best-effort: cleanup after failure or teardown
				if o == c.client {
					c.client.closeAfterReply = true
				}
				c.W.WriteOK()
				return
			}
		}
		c.Err("ERR No such client")
		return
	}
	if len(c.Args)%2 != 0 {
		c.SyntaxErr()
		return
	}
	var id int64
	var addr, laddr, typ string
	var user *aclHandle
	var maxAge int64
	skipme := true
	for i := 2; i < len(c.Args); i += 2 {
		v := c.Arg(i + 1)
		switch strings.ToLower(c.Arg(i)) {
		case "id":
			n, ok := parseInt(c.Args[i+1])
			if !ok || n <= 0 {
				c.Err("ERR client-id should be greater than 0")
				return
			}
			id = n
		case "addr":
			addr = v
		case "laddr":
			laddr = v
		case "type":
			typ = strings.ToLower(v)
			switch typ {
			case "slave":
				typ = "replica"
			case "normal", "replica", "master", "pubsub":
			default:
				c.Err("ERR Unknown client type '" + v + "'")
				return
			}
		case "user":
			if user = s.aclHandle(v); user == nil {
				c.Err("ERR No such user '" + v + "'")
				return
			}
		case "skipme":
			switch strings.ToLower(v) {
			case "yes":
				skipme = true
			case "no":
				skipme = false
			default:
				c.SyntaxErr()
				return
			}
		case "maxage":
			n, ok := parseInt(c.Args[i+1])
			if !ok {
				c.Err(errNotInt)
				return
			}
			maxAge = n
		default:
			c.SyntaxErr()
			return
		}
	}
	var killed int64
	for _, o := range s.sortedClients() {
		if id != 0 && o.id != id || addr != "" && o.addr != addr || laddr != "" && o.laddr != laddr ||
			typ != "" && clientType(o) != typ || user != nil && o.userRef.Load() != user {
			continue
		}
		if maxAge > 0 && time.Since(o.created) < time.Duration(maxAge)*time.Second {
			continue
		}
		if o == c.client && skipme {
			continue
		}
		_ = o.conn.Close() // best-effort: cleanup after failure or teardown
		if o == c.client {
			c.client.closeAfterReply = true
		}
		killed++
	}
	c.W.WriteInt(killed)
}

func cmdConfig(c *Ctx) {
	cfg := c.server.cfg
	switch strings.ToLower(c.Arg(1)) {
	case "get":
		if len(c.Args) < 3 {
			c.WrongSubArgs()
			return
		}
		seen := map[string]bool{}
		var pairs [][2]string
		for _, p := range c.Args[2:] {
			for _, kv := range cfg.Get(string(p)) {
				if !seen[kv[0]] {
					seen[kv[0]] = true
					pairs = append(pairs, kv)
				}
			}
		}
		c.W.WriteMapLen(len(pairs))
		for _, kv := range pairs {
			c.W.WriteBulkString(kv[0])
			c.W.WriteBulkString(kv[1])
		}
	case "set":
		if len(c.Args) < 4 || len(c.Args)%2 != 0 {
			c.WrongSubArgs()
			return
		}
		c.server.configSetMu.Lock()
		defer c.server.configSetMu.Unlock()
		if name := c.server.configSetOpens(c.Args[2:]); name != "" {
			c.Err("ERR " + name + " would let clients from other hosts connect without a password; " +
				"set allow-no-auth yes at startup to allow it")
			return
		}
		// tlsOld holds the previous values of the tls-* parameters set
		// here: they are applied together, by one rebuild of the TLS
		// configuration, and put back if that fails.
		var tlsOld [][2]string
		for i := 2; i < len(c.Args); i += 2 {
			name := strings.ToLower(c.Arg(i))
			if config.IsTLSReloadParam(name) {
				tlsOld = append(tlsOld, [2]string{name, cfg.Get(name)[0][1]})
			}
			if err := cfg.SetFromClient(c.Arg(i), c.Arg(i+1), c.client.isLocal()); err != nil {
				c.server.restoreConfig(tlsOld)
				c.Err("ERR " + err.Error())
				return
			}
			c.server.applyConfigChange(name)
		}
		if tlsOld != nil {
			if err := c.server.reloadTLS(); err != nil {
				c.server.restoreConfig(tlsOld)
				c.Err("ERR CONFIG SET failed (possibly related to argument '" + tlsOld[0][0] +
					"') - Unable to update TLS configuration: " + err.Error())
				return
			}
		}
		c.W.WriteOK()
	case "resetstat":
		c.server.resetStats()
		c.W.WriteOK()
	case "rewrite":
		if err := cfg.Rewrite(); err != nil {
			if errors.Is(err, config.ErrNoConfigFile) {
				c.Err("ERR " + err.Error())
				return
			}
			c.Err("ERR Rewriting config file: " + err.Error())
			return
		}
		c.W.WriteOK()
	case "help":
		c.writeHelp("CONFIG", []string{
			"GET <pattern>", "    Return parameters matching the glob-like <pattern> and their values.",
			"SET <directive> <value>", "    Set the configuration <directive> to <value>.",
			"RESETSTAT", "    Reset statistics reported by the INFO command.",
			"REWRITE", "    Rewrite the configuration file.",
		})
	default:
		c.UnknownSub()
	}
}

// restoreConfig puts back the parameter values in old (name, value pairs),
// latest first, after a CONFIG SET that could not be applied whole.
func (s *Server) restoreConfig(old [][2]string) {
	for i := len(old) - 1; i >= 0; i-- {
		if err := s.cfg.Set(old[i][0], old[i][1], false); err != nil {
			s.log.Warn("cannot restore a parameter after a failed CONFIG SET", "name", old[i][0], "err", err)
		}
	}
}

// applyConfigChange reacts to runtime config changes.
func (s *Server) applyConfigChange(name string) {
	switch name {
	case "tracking-table-max-keys":
		// Start evicting now rather than at the next tracked read.
		s.trackCheckLimit()
	case "appendonly":
		if s.cfg.AppendOnly.Load() {
			go s.enableAOF()
		} else {
			s.propagator.closeAOF()
		}
	case "maxmemory":
		// The cron refreshes the client output sum only while maxmemory is
		// set; take a fresh one before the new limit is checked.
		s.refreshClientOutput()
		s.startBackgroundEviction()
	case "appendfsync":
		s.propagator.setAppendFsync(s.cfg.AppendFsync)
	case "lfu-log-factor":
		s.keyspace.LFULogFactor.Store(s.cfg.LFULogFactor.Load())
	case "lfu-decay-time":
		s.keyspace.LFUDecayTime.Store(s.cfg.LFUDecayTime.Load())
	case "requirepass", "acllog-max-len":
		// requirepass becomes the default user's password; connections
		// that are authenticated stay so, like Redis.
		s.aclApplyConfig(name)
	case "cluster-node-timeout", "cluster-require-full-coverage", "cluster-replica-no-failover",
		"cluster-announce-ip", "cluster-announce-port", "cluster-announce-bus-port", "cluster-announce-tls-port":
		s.applyClusterConfig(name)
	case "vset-gpu", "vset-gpu-socket", "dir":
		s.gpu.reconfigure(s.gpuSocket())
	}
}

// resetStats zeroes the counters CONFIG RESETSTAT resets.
func (s *Server) resetStats() {
	st := &s.stats
	s.hot.reset() // commands, keyspace hits and misses, net input and output
	st.connections.Store(0)
	st.rejected.Store(0)
	st.expiredKeys.Store(0)
	st.evictedKeys.Store(0)
	st.pubsubMessages.Store(0)
	st.errorReplies.Store(0)
	st.replyCoalesced.Store(0)
	st.loopHandoffsPredicted.Store(0)
	st.loopHandoffsSlow.Store(0)
	st.loopHandoffsOther.Store(0)
	// Redis's resetServerStats zeroes stat_client_outbuf_limit_disconnections.
	s.obufDisconnections.Store(0)
	// acl_access_denied_auth survives RESETSTAT, as in Redis 8.4.
	s.hot.resetCommands()
	for _, cmd := range s.commands {
		cmd.Calls.Store(0)
		cmd.Nanos.Store(0)
		cmd.Rejected.Store(0)
		cmd.Failed.Store(0)
	}
}

func cmdTime(c *Ctx) {
	now := c.server.Now()
	c.W.WriteArrayLen(2)
	c.W.WriteBulkString(strconv.FormatInt(now.Unix(), 10))
	c.W.WriteBulkString(strconv.FormatInt(int64(now.Nanosecond()/1000), 10))
}

func cmdLastSave(c *Ctx) { c.W.WriteInt(c.server.stats.lastSaveTime.Load()) }

func cmdSave(c *Ctx) {
	if c.server.bgsave.Load() {
		c.Err("ERR Background save already in progress")
		return
	}
	if err := c.server.saveSync(); err != nil {
		c.Err("ERR " + err.Error())
		return
	}
	c.W.WriteOK()
}

func cmdBgSave(c *Ctx) {
	if len(c.Args) == 2 && !c.Is(1, "schedule") {
		c.SyntaxErr()
		return
	}
	if err := c.server.bgSave(); err != nil {
		if len(c.Args) == 2 {
			c.W.WriteSimple("Background saving scheduled")
			return
		}
		c.Err("ERR " + err.Error())
		return
	}
	c.W.WriteSimple("Background saving started")
}

func cmdBgRewriteAOF(c *Ctx) {
	// Take the flag before replying, as Redis does, so INFO and a second
	// BGREWRITEAOF see the rewrite as soon as this one is acknowledged.
	if !c.server.aofRewriting.CompareAndSwap(false, true) {
		c.Err("ERR Background append only file rewriting already in progress")
		return
	}
	srv := c.server // the context is reused once the handler returns
	go func() { _ = srv.rewriteAOFHeld() }()
	c.W.WriteSimple("Background append only file rewriting started")
}

func cmdShutdown(c *Ctx) {
	save := len(c.server.cfg.Save) > 0 || c.server.cfg.AppendOnly.Load()
	for i := 1; i < len(c.Args); i++ {
		switch {
		case c.Is(i, "nosave"):
			save = false
		case c.Is(i, "save"):
			save = true
		case c.Is(i, "now"), c.Is(i, "force"):
		case c.Is(i, "abort"):
			c.Err("ERR No shutdown in progress.")
			return
		default:
			c.SyntaxErr()
			return
		}
	}
	save = save && !c.server.cfg.AppendOnly.Load()
	if c.client == nil {
		srv := c.server // the context is reused once the handler returns
		go func() { _ = srv.Shutdown(save) }()
		return
	}
	// The shutdown waits for in-flight commands, this one included, so the
	// client loop runs it after this command (see serveClient).
	c.client.shutdownReq = true
	c.client.shutdownSave = save
}

func cmdMonitor(c *Ctx) {
	cl := c.client
	if cl.isMonitor {
		c.W.WriteOK()
		return
	}
	cl.setFixedClass(config.ClassPubSub)
	cl.startPush()
	c.server.monitorsMu.Lock()
	c.server.monitors[cl] = struct{}{}
	c.server.monitorN.Add(1)
	c.server.monitorsMu.Unlock()
	cl.isMonitor = true
	c.W.WriteOK()
}

func cmdMemory(c *Ctx) {
	switch strings.ToLower(c.Arg(1)) {
	case "usage":
		if len(c.Args) != 3 && len(c.Args) != 5 {
			c.SyntaxErr()
			return
		}
		if len(c.Args) == 5 && !c.Is(3, "samples") {
			c.SyntaxErr()
			return
		}
		key := c.Arg(2)
		var mem int64 = -1
		c.withKeys([]string{key}, false, func() {
			db := c.server.newDB(c.client, false, c.DB.Now)
			db.NoTouch = true
			if e := db.Lookup(key); e != nil {
				mem = storage.EntryOverhead + int64(len(key)) + storage.ValueBytes(e.Value)
			}
		})
		if mem < 0 {
			c.W.WriteNull()
			return
		}
		c.W.WriteInt(mem)
	case "stats":
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		used := c.server.keyspace.UsedMemory()
		outNormal, outReplica := c.server.clientOutput()
		var keys int64
		for d := 0; d < c.server.keyspace.NumDB; d++ {
			keys += c.server.keyspace.DBSize(d)
		}
		pairs := []struct {
			k string
			v int64
		}{
			{"peak.allocated", int64(ms.HeapSys)}, {"total.allocated", int64(ms.HeapAlloc)},
			{"startup.allocated", 0}, {"replication.backlog", c.server.replication.backlogBytes()},
			{"clients.slaves", outReplica}, {"clients.normal", outNormal},
			{"aof.buffer", 0}, {"keys.count", keys}, {"dataset.bytes", used},
		}
		c.W.WriteMapLen(len(pairs))
		for _, p := range pairs {
			c.W.WriteBulkString(p.k)
			c.W.WriteInt(p.v)
		}
	case "doctor":
		c.W.WriteVerbatim("Hi Sam, I can't find any memory issue in your instance. I can only account for what occurs on this base.", "txt")
	case "purge":
		debug.FreeOSMemory()
		c.W.WriteOK()
	case "malloc-stats":
		c.W.WriteVerbatim("Stats not supported for the current allocator (Go runtime)", "txt")
	case "help":
		c.writeHelp("MEMORY", []string{
			"DOCTOR", "    Return memory problems reports.",
			"MALLOC-STATS", "    Return internal statistics report from the memory allocator.",
			"PURGE", "    Attempt to purge dirty pages for reclamation by the allocator.",
			"STATS", "    Return information about the memory usage of the server.",
			"USAGE <key> [SAMPLES <count>]", "    Return memory in bytes used by <key> and its value.",
		})
	default:
		c.UnknownSub()
	}
}

// cmdLatency is LATENCY. LATEST, HISTORY and RESET answer from the events
// recorded (latency.go: loop-stall only); DOCTOR, GRAPH and HISTOGRAM
// answer as with no samples.
func cmdLatency(c *Ctx) {
	switch strings.ToLower(c.Arg(1)) {
	case "latest":
		rows := c.server.latency.latest()
		c.W.WriteArrayLen(len(rows))
		for _, r := range rows {
			c.W.WriteArrayLen(4)
			c.W.WriteBulkString(r.event)
			c.W.WriteInt(r.time)
			c.W.WriteInt(r.ms)
			c.W.WriteInt(r.max)
		}
	case "history":
		samples := c.server.latency.history(c.ArgOr(2))
		c.W.WriteArrayLen(len(samples))
		for _, s := range samples {
			c.W.WriteArrayLen(2)
			c.W.WriteInt(s.time)
			c.W.WriteInt(s.ms)
		}
	case "reset":
		events := make([]string, 0, max(len(c.Args)-2, 0))
		for i := 2; i < len(c.Args); i++ {
			events = append(events, c.Arg(i))
		}
		c.W.WriteInt(int64(c.server.latency.reset(events...)))
	case "doctor":
		c.W.WriteVerbatim("Dave, no latency spike was observed during the lifetime of this instance, nice job.", "txt")
	case "graph":
		c.Err("ERR No samples available for event '" + c.ArgOr(2) + "'")
	case "histogram":
		c.W.WriteMapLen(0)
	case "help":
		c.writeHelp("LATENCY", []string{"DOCTOR", "LATEST", "HISTORY <event>", "RESET [<event> ...]", "HISTOGRAM [COMMAND ...]"})
	default:
		c.UnknownSub()
	}
}

// ArgOr returns arg i or "".
func (c *Ctx) ArgOr(i int) string {
	if i < len(c.Args) {
		return c.Arg(i)
	}
	return ""
}

func cmdLolwut(c *Ctx) {
	c.W.WriteVerbatim("DistCache ver. "+Version+" (Redis "+RedisVersion+" compatible)\n", "txt")
}

func cmdModule(c *Ctx) {
	switch strings.ToLower(c.Arg(1)) {
	case "list":
		c.server.writeModuleList(c)
	case "help":
		c.writeHelp("MODULE", []string{"LIST", "    Return a list of loaded modules."})
	default:
		c.Err("ERR DistCache does not support modules")
	}
}

// errDebugNotAllowed is Redis's reply when enable-debug-command refuses DEBUG.
const errDebugNotAllowed = `ERR DEBUG command not allowed. If the enable-debug-command option is set to "local", ` +
	`you can run it from a local connection, otherwise you need to set this option in the configuration file, ` +
	`and then restart the server.`

// cmdDebug implements DEBUG. Its subcommands can stall, crash or reload the
// server, so enable-debug-command must allow the connection first. The
// command is registered no_multi: DIGEST and RELOAD lock every shard
// themselves and would deadlock inside EXEC, which already holds locks.
func cmdDebug(c *Ctx) {
	switch mode := c.server.cfg.EnableDebugCommand(); {
	case mode == "yes":
	case mode == "local" && c.client.isLocal():
	default:
		c.Err(errDebugNotAllowed)
		return
	}
	switch strings.ToLower(c.Arg(1)) {
	case "panic":
		// Deliberate crash used by resilience tests; invokeHandler recovers it
		// and replies with an error, so the server keeps running.
		panic("DEBUG PANIC")
	case "sleep":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		f, ok := parseFloat(c.Args[2])
		if !ok {
			c.Err(errNotFloat)
			return
		}
		time.Sleep(time.Duration(f * float64(time.Second)))
		c.W.WriteOK()
	case "set-active-expire":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		c.server.cfg.ActiveExpire.Store(c.Arg(2) != "0")
		c.W.WriteOK()
	case "object":
		if len(c.Args) != 3 {
			c.WrongSubArgs()
			return
		}
		var out string
		var encErr error
		found := false
		c.withKeys([]string{c.Arg(2)}, false, func() {
			db := c.server.newDB(c.client, false, c.DB.Now)
			db.NoTouch = true
			if e := db.Lookup(c.Arg(2)); e != nil {
				found = true
				var n int64
				if n, encErr = storage.DumpSize(e.Value); encErr == nil {
					out = fmt.Sprintf("Value at:0x0 refcount:1 encoding:%s serializedlength:%d lru:%d lru_seconds_idle:%d",
						c.server.objectEncoding(e.Value), n, e.LRU(), c.server.keyspace.Clock.Load()-e.LRU())
				}
			}
		})
		if encErr != nil {
			c.Err("ERR DEBUG OBJECT failed: " + encErr.Error())
			return
		}
		if !found {
			c.Err(errNoSuchKey)
			return
		}
		c.W.WriteSimple(out)
	case "reload":
		if err := c.server.debugReload(); err != nil {
			c.Err("ERR " + err.Error())
			return
		}
		c.W.WriteOK()
	case "log":
		c.server.log.Warn("DEBUG LOG: " + strings.Join(argStrings(c.Args[2:]), " "))
		c.W.WriteOK()
	case "change-repl-id":
		c.server.replication.changeReplID()
		c.W.WriteOK()
	case "digest":
		d, err := c.server.digest()
		if err != nil {
			c.Err("ERR DEBUG DIGEST failed: " + err.Error())
			return
		}
		c.W.WriteBulkString(d)
	case "jmap", "quicklist-packed-threshold", "stringmatch-len", "listpack", "set-disable-deny-scripts",
		"replybuffer", "dict-resizing", "pause-cron":
		c.W.WriteOK()
	case "help":
		c.writeHelp("DEBUG", []string{"SLEEP <seconds>", "SET-ACTIVE-EXPIRE <0|1>", "OBJECT <key>", "RELOAD", "LOG <message>", "DIGEST", "CHANGE-REPL-ID"})
	default:
		c.UnknownSub()
	}
}

// debugReload saves and reloads the dataset (DEBUG RELOAD).
func (s *Server) debugReload() error {
	var buf bytesBuf
	// Never compressed: the snapshot stays in memory and is read right back.
	if err := s.writeSnapshot(&buf, false, nil); err != nil {
		return err
	}
	s.keyspace.HoldSnapshots()
	defer s.keyspace.ReleaseSnapshots()
	s.keyspace.LockAll(true)
	defer s.keyspace.UnlockAll(true)
	s.keyspace.FlushAll()
	// Redis empties the dataset through emptyData, which sends the
	// tracking flush null.
	s.trackFlush()
	_, err := s.loadSnapshot(newBufioReader(buf.b))
	return err
}

// digest returns a dataset fingerprint independent of iteration order. It
// fails when a value cannot be encoded: a partial value must not be hashed.
func (s *Server) digest() (string, error) {
	var encErr error
	var acc [20]byte
	s.keyspace.LockAll(false)
	defer s.keyspace.UnlockAll(false)
	empty := true
	for i := 0; i < s.keyspace.NumShards() && encErr == nil; i++ {
		for d := 0; d < s.keyspace.NumDB && encErr == nil; d++ {
			s.keyspace.ForEachInShard(i, d, func(k string, e *storage.Entry) bool {
				empty = false
				h, err := entryDigest(d, k, e)
				if err != nil {
					encErr = fmt.Errorf("key %q: %w", k, err)
					return false
				}
				for j := range acc {
					acc[j] ^= h[j]
				}
				return true
			})
		}
	}
	if encErr != nil {
		return "", encErr
	}
	if empty {
		return strings.Repeat("0", 40), nil
	}
	return fmt.Sprintf("%x", acc), nil
}

// canonicalValue orders unordered collections for digest purposes.
func canonicalValue(v any) any {
	switch x := v.(type) {
	case *ds.Set:
		m := x.Members()
		sort.Strings(m)
		l := ds.NewList()
		for _, s := range m {
			l.PushBack([]byte(s))
		}
		return l
	case *ds.Hash:
		var fields []string
		x.ForEach(0, func(f string, _ []byte) bool { fields = append(fields, f); return true })
		sort.Strings(fields)
		l := ds.NewList()
		for _, f := range fields {
			val, _ := x.Get(f, 0)
			l.PushBack([]byte(f))
			l.PushBack(val)
		}
		return l
	}
	return v
}

func cmdRole(c *Ctx) { c.server.replication.writeRole(c) }

// ---- INFO ----

func cmdInfo(c *Ctx) {
	sections := map[string]bool{}
	all := false
	everything := false
	if len(c.Args) == 1 {
		sections["default"] = true
	}
	for _, a := range c.Args[1:] {
		s := strings.ToLower(string(a))
		switch s {
		case "all":
			all = true
		case "everything":
			everything = true
		default:
			sections[s] = true
		}
	}
	def := sections["default"]
	want := func(name string, inDefault bool) bool {
		return everything || (all && name != "commandstats" && name != "latencystats") || sections[name] || (def && inDefault)
	}
	if all || everything {
		def = true
	}
	var b strings.Builder
	add := func(title string, kv ...any) {
		if b.Len() > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("# " + title + "\r\n")
		for i := 0; i+1 < len(kv); i += 2 {
			fmt.Fprintf(&b, "%v:%v\r\n", kv[i], kv[i+1])
		}
	}
	s := c.server
	now := time.Now()
	uptime := int64(now.Sub(s.startTime).Seconds())
	if want("server", true) {
		add("Server",
			"redis_version", RedisVersion,
			"distcache_version", Version,
			"redis_git_sha1", "00000000",
			"redis_git_dirty", 0,
			"redis_build_id", "distcache",
			"redis_mode", s.serverMode(),
			"os", runtime.GOOS+" "+runtime.GOARCH,
			"arch_bits", strconv.IntSize,
			"multiplexing_api", s.multiplexingAPI(),
			"atomicvar_api", "go-atomic",
			"go_version", runtime.Version(),
			"process_id", os.Getpid(),
			"process_supervised", "no",
			"run_id", s.runID,
			"tcp_port", s.cfg.Port,
			"server_time_usec", now.UnixMicro(),
			"uptime_in_seconds", uptime,
			"uptime_in_days", uptime/86400,
			"hz", s.cfg.Hz.Load(),
			"configured_hz", s.cfg.Hz.Load(),
			"lru_clock", s.keyspace.Clock.Load()&((1<<24)-1),
			"executable", executable(),
			"config_file", s.cfg.ConfigFile,
			"io_threads_active", 0,
			"shards", s.keyspace.NumShards(),
			"gomaxprocs", runtime.GOMAXPROCS(0),
			"threads", s.cfg.Threads(),
		)
	}
	if want("clients", true) {
		var blocked, pubsub, watching int
		for _, o := range s.sortedClients() {
			if o.blockedNow.Load() {
				blocked++
			}
			if o.inPubSub() {
				pubsub++
			}
			if o.watchCount.Load() > 0 {
				watching++
			}
		}
		add("Clients",
			"connected_clients", s.clientCount(),
			"cluster_connections", s.clusterConnections(),
			"maxclients", s.cfg.MaxClients.Load(),
			"client_recent_max_input_buffer", 0,
			"client_recent_max_output_buffer", 0,
			"blocked_clients", blocked,
			"tracking_clients", s.tracking.clients.Load(),
			"pubsub_clients", pubsub,
			"watching_clients", watching,
			"clients_in_timeout_table", blocked,
			"total_watched_keys", s.watches.count.Load(),
			"total_blocking_keys", s.blocker.count.Load(),
		)
	}
	if want("memory", true) {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		outNormal := s.clientOutputNormal()
		replTotal, outReplica := s.propagator.replBuffers()
		dataset := s.keyspace.UsedMemory()
		used := dataset + outNormal + outReplica
		cs := s.keyspace.CompressionStats()
		maxm := s.cfg.MaxMemory.Load()
		add("Memory",
			"used_memory", used,
			"used_memory_human", humanBytes(used),
			"used_memory_rss", ms.Sys,
			"used_memory_rss_human", humanBytes(int64(ms.Sys)),
			"used_memory_peak", ms.HeapSys,
			"used_memory_peak_human", humanBytes(int64(ms.HeapSys)),
			"used_memory_dataset", dataset,
			"go_heap_alloc", ms.HeapAlloc,
			"go_heap_objects", ms.HeapObjects,
			"go_gc_cycles", ms.NumGC,
			"gc_heap_floor", s.cfg.GCHeapFloorString(),
			"gc_heap_floor_effective", gcfloor.Applied(),
			"gc_heap_floor_effective_human", humanBytes(gcfloor.Applied()),
			"gc_percent", gcfloor.GOGC(),
			"gc_memory_limit", s.cfg.GCMemoryLimitString(),
			"gc_memory_limit_effective", gcfloor.EffectiveLimit(),
			"gc_memory_limit_effective_human", humanBytes(gcfloor.EffectiveLimit()),
			"gc_heap_goal", gcfloor.HeapGoal(),
			"maxmemory", maxm,
			"maxmemory_human", humanBytes(maxm),
			"maxmemory_policy", config.PolicyName(s.cfg.MaxMemoryPolicy.Load()),
			"mem_fragmentation_ratio", fmt.Sprintf("%.2f", float64(ms.Sys)/float64(max64(used, 1))),
			"mem_total_replication_buffers", replTotal,
			"mem_clients_slaves", outReplica,
			"mem_clients_normal", outNormal,
			"mem_allocator", "go-"+runtime.Version(),
			"lazyfree_pending_objects", 0,
			"compressed_values", cs.Values,
			"compressed_bytes_original", cs.Original,
			"compressed_bytes_stored", cs.Stored,
		)
	}
	if want("persistence", true) {
		aofSize, aofOn, _ := s.propagator.aofStats()
		status := "ok"
		if !s.stats.lastBgsaveOK.Load() {
			status = "err"
		}
		aofStatus := "ok"
		if !s.stats.lastAofRewriteOK.Load() {
			aofStatus = "err"
		}
		add("Persistence",
			"loading", b2i(s.loading.Load()),
			"async_loading", 0,
			"current_cow_peak", 0,
			"rdb_changes_since_last_save", s.stats.dirtySinceSave.Load(),
			"rdb_bgsave_in_progress", b2i(s.bgsave.Load()),
			"rdb_last_save_time", s.stats.lastSaveTime.Load(),
			"rdb_last_bgsave_status", status,
			"rdb_last_bgsave_time_sec", s.stats.lastBgsaveSeconds.Load(),
			"aof_enabled", b2i(aofOn),
			"aof_rewrite_in_progress", b2i(s.aofRewriting.Load()),
			"aof_rewrite_scheduled", 0,
			"aof_last_bgrewrite_status", aofStatus,
			"aof_rewrites", s.stats.aofRewrites.Load(),
			"aof_current_size", aofSize,
			"snapshot_format", "dcsnap-v1",
		)
	}
	if want("stats", true) {
		add("Stats",
			"total_connections_received", s.stats.connections.Load(),
			"total_commands_processed", s.hot.commands(),
			"instantaneous_ops_per_sec", s.stats.instantaneousOps.Load(),
			"total_net_input_bytes", s.hot.netIn(),
			"total_net_output_bytes", s.hot.netOut(),
			"rejected_connections", s.stats.rejected.Load(),
			"sync_full", s.stats.syncFull.Load(),
			"sync_partial_ok", s.stats.syncPartialOK.Load(),
			"sync_partial_err", s.stats.syncPartialErr.Load(),
			"expired_keys", s.stats.expiredKeys.Load(),
			"evicted_keys", s.stats.evictedKeys.Load(),
			"evicted_clients", s.stats.evictedClients.Load(),
			"total_eviction_exceeded_time", 0,
			"keyspace_hits", s.hot.hits(),
			"keyspace_misses", s.hot.misses(),
			"pubsub_channels", s.pubsubChannels(),
			"pubsub_patterns", s.pubsubPatterns(),
			"pubsubshard_channels", s.pubsubShardChannels(),
			"total_blocking_keys", s.blocker.count.Load(),
			"tracking_total_keys", s.tracking.keys.Load(),
			"tracking_total_items", s.tracking.items.Load(),
			"tracking_total_prefixes", s.tracking.prefixCount(),
			"total_error_replies", s.stats.errorReplies.Load(),
			"total_writes_processed", s.stats.totalWritesProc.Load(),
			"client_output_buffer_limit_disconnections", s.obufDisconnections.Load(),
			"acl_access_denied_auth", s.aclDeniedAuth.Load(),
			"acl_access_denied_cmd", s.acl.deniedCmd.Load(),
			"acl_access_denied_key", s.acl.deniedKey.Load(),
			"acl_access_denied_channel", s.acl.deniedChannel.Load(),
			"total_pubsub_messages", s.stats.pubsubMessages.Load(),
			"reply_coalesced", s.stats.replyCoalesced.Load(),
			"loop_clients", s.loopClients(),
			"loop_handoffs_predicted", s.stats.loopHandoffsPredicted.Load(),
			"loop_handoffs_slow", s.stats.loopHandoffsSlow.Load(),
			"loop_handoffs_other", s.stats.loopHandoffsOther.Load(),
		)
	}
	if want("replication", true) {
		b.WriteString("\r\n")
		b.WriteString(s.replication.infoSection())
	}
	if want("cpu", true) {
		u, sy := cpuTimes()
		add("CPU",
			"used_cpu_sys", fmt.Sprintf("%.6f", sy),
			"used_cpu_user", fmt.Sprintf("%.6f", u),
			"goroutines", runtime.NumGoroutine(),
		)
	}
	if want("modules", true) {
		add("Modules", s.moduleInfoLines()...)
	}
	if want("commandstats", false) {
		var kv []any
		names := make([]string, 0, len(s.commands))
		for n := range s.commands {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			cmd := s.commands[n]
			calls, nanos := s.hot.callsOf(cmd)
			if calls == 0 && cmd.Rejected.Load() == 0 {
				continue
			}
			usec := nanos / 1000
			per := 0.0
			if calls > 0 {
				per = float64(nanos) / 1000 / float64(calls)
			}
			kv = append(kv, "cmdstat_"+n, fmt.Sprintf("calls=%d,usec=%d,usec_per_call=%.2f,rejected_calls=%d,failed_calls=%d",
				calls, usec, per, cmd.Rejected.Load(), cmd.Failed.Load()))
		}
		add("Commandstats", kv...)
	}
	if want("errorstats", false) {
		add("Errorstats")
	}
	if want("cluster", true) {
		add("Cluster", "cluster_enabled", b2i(s.cluster != nil))
	}
	if want("keyspace", true) {
		var kv []any
		for d := 0; d < s.keyspace.NumDB; d++ {
			n := s.keyspace.DBSize(d)
			if n == 0 {
				continue
			}
			kv = append(kv, "db"+strconv.Itoa(d), fmt.Sprintf("keys=%d,expires=%d,avg_ttl=0,subexpiry=0", n, s.keyspace.ExpiresCount(d)))
		}
		add("Keyspace", kv...)
	}
	if want("gpu", false) {
		add("Gpu", s.gpuInfoFields()...)
	}
	out := b.String()
	if out != "" {
		out += "\r\n"
	}
	c.W.WriteVerbatim(out, "txt")
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func humanBytes(n int64) string {
	f := float64(n)
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.2fT", f/(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.2fG", f/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.2fM", f/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.2fK", f/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

func executable() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	return p
}

func (s *Server) pubsubChannels() int {
	s.pubsub.mu.RLock()
	defer s.pubsub.mu.RUnlock()
	return len(s.pubsub.channels)
}

func (s *Server) pubsubPatterns() int {
	s.pubsub.mu.RLock()
	defer s.pubsub.mu.RUnlock()
	return len(s.pubsub.patterns)
}

func (s *Server) pubsubShardChannels() int {
	s.pubsub.mu.RLock()
	defer s.pubsub.mu.RUnlock()
	return len(s.pubsub.shard)
}

func cmdWait(c *Ctx) {
	n, ok := c.Int(1)
	if !ok {
		return
	}
	to, ok := c.Int(2)
	if !ok {
		return
	}
	if to < 0 {
		c.Err(errNegTimeout)
		return
	}
	c.W.WriteInt(int64(c.server.replication.waitReplicas(int(n), to)))
}

func cmdWaitAOF(c *Ctx) {
	local, ok := c.Int(1)
	if !ok {
		return
	}
	n, ok := c.Int(2)
	if !ok {
		return
	}
	to, ok := c.Int(3)
	if !ok {
		return
	}
	_, aofOn, _ := c.server.propagator.aofStats()
	if local > 0 && !aofOn {
		c.Err("ERR WAITAOF cannot be used when numlocal is set but appendonly is disabled.")
		return
	}
	if aofOn {
		p := c.server.propagator
		p.ioMu.Lock()
		p.lock()
		p.flushAOFLocked()
		f := p.aofFile
		p.unlock()
		p.ioMu.Unlock()
		if f != nil {
			_ = f.Sync()
		}
	}
	reps := c.server.replication.waitReplicas(int(n), to)
	c.W.WriteArrayLen(2)
	c.W.WriteInt(int64(b2i(aofOn)))
	c.W.WriteInt(int64(reps))
}
