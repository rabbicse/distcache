// Package fakeresp is a small in-memory RESP2 server for the gateway's
// tests. It implements the commands the gateway sends (PING, AUTH, GET,
// SET, DEL, INCRBY, MGET, PUBLISH, SUBSCRIBE, ASKING, CLUSTER SLOTS), logs
// every command it receives, and lets a test intercept commands to answer
// MOVED, ASK or anything else.
package fakeresp

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
)

// SlotRange is one CLUSTER SLOTS entry: slots From to To served by Addr.
type SlotRange struct {
	From, To int
	Addr     string
}

// Conn is the state of one client connection, given to Intercept.
type Conn struct {
	// Asking is true for the command right after ASKING.
	Asking bool
	// User is the authenticated user ("" before AUTH).
	User string
}

// Server is a fake RESP server.
type Server struct {
	ln net.Listener

	mu        sync.Mutex
	users     map[string]string
	slots     []SlotRange
	intercept func(c *Conn, args []string) []byte
	data      map[string]string
	log       [][]string
	subs      map[string]map[*subscriber]bool
	conns     map[net.Conn]bool
	wg        sync.WaitGroup
}

type subscriber struct {
	mu sync.Mutex
	w  *bufio.Writer
}

// Start listens on a free loopback port and serves until Close.
func Start() (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, data: map[string]string{}, subs: map[string]map[*subscriber]bool{}, conns: map[net.Conn]bool{}}
	s.wg.Go(s.accept)
	return s, nil
}

// Addr is the listening address.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops the server and closes every connection.
func (s *Server) Close() {
	_ = s.ln.Close() // ends accept
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close() // ends the connection's goroutine
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// SetUsers sets the user names and passwords. When non-empty, every command
// but AUTH needs authentication; "default" is the user of AUTH <password>.
func (s *Server) SetUsers(users map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = users
}

// SetSlots sets the CLUSTER SLOTS answer; nil answers "cluster support
// disabled".
func (s *Server) SetSlots(slots []SlotRange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slots = slots
}

// SetIntercept installs f, which sees every command first; a non-nil reply
// is sent instead of the normal handling.
func (s *Server) SetIntercept(f func(c *Conn, args []string) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intercept = f
}

// DropConns closes every client connection but keeps listening, as a
// server does when it times out idle clients.
func (s *Server) DropConns() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		_ = c.Close() // ends the connection's goroutine
	}
}

// Set stores a string value.
func (s *Server) Set(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
}

// Get returns a stored value.
func (s *Server) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	return v, ok
}

// Keys returns every stored key.
func (s *Server) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.data))
	for k := range s.data {
		out = append(out, k)
	}
	return out
}

// Log returns every command received so far, in order.
func (s *Server) Log() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]string(nil), s.log...)
}

// Count returns how many commands named name (case-insensitive) arrived.
func (s *Server) Count(name string) int {
	n := 0
	for _, c := range s.Log() {
		if strings.EqualFold(c[0], name) {
			n++
		}
	}
	return n
}

// Subscribers returns the number of subscriptions to channel.
func (s *Server) Subscribers(channel string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs[channel])
}

// Publish delivers msg to the subscribers of channel and returns how many.
func (s *Server) Publish(channel, msg string) int {
	s.mu.Lock()
	subs := make([]*subscriber, 0, len(s.subs[channel]))
	for sub := range s.subs[channel] {
		subs = append(subs, sub)
	}
	s.mu.Unlock()
	for _, sub := range subs {
		sub.mu.Lock()
		_, _ = sub.w.Write(Array(Bulk("message"), Bulk(channel), Bulk(msg)))
		_ = sub.w.Flush() // a gone subscriber is cleaned up by its reader
		sub.mu.Unlock()
	}
	return len(subs)
}

func (s *Server) accept() {
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[nc] = true
		s.mu.Unlock()
		s.wg.Go(func() { s.serve(nc) })
	}
}

func (s *Server) serve(nc net.Conn) {
	sub := &subscriber{w: bufio.NewWriter(nc)}
	var channels []string
	defer func() {
		s.mu.Lock()
		delete(s.conns, nc)
		for _, ch := range channels {
			delete(s.subs[ch], sub)
		}
		s.mu.Unlock()
		_ = nc.Close()
	}()
	br := bufio.NewReader(nc)
	c := &Conn{}
	for {
		args, err := readCommand(br)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.log = append(s.log, args)
		s.mu.Unlock()
		reply := s.handle(c, args, func(ch string) {
			s.mu.Lock()
			if s.subs[ch] == nil {
				s.subs[ch] = map[*subscriber]bool{}
			}
			s.subs[ch][sub] = true
			s.mu.Unlock()
			channels = append(channels, ch)
		})
		sub.mu.Lock()
		_, _ = sub.w.Write(reply)
		err = sub.w.Flush()
		sub.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// handle answers one command.
func (s *Server) handle(c *Conn, args []string, subscribe func(string)) []byte {
	s.mu.Lock()
	intercept, users, slots := s.intercept, s.users, s.slots
	s.mu.Unlock()
	if intercept != nil {
		r := intercept(c, args)
		if r != nil {
			c.Asking = false
			return r
		}
	}
	c.Asking = false
	name := strings.ToUpper(args[0])
	if len(users) > 0 && c.User == "" && name != "AUTH" {
		return Err("NOAUTH Authentication required.")
	}
	switch name {
	case "PING":
		return Status("PONG")
	case "AUTH":
		user, pass := "default", ""
		switch len(args) {
		case 2:
			pass = args[1]
		case 3:
			user, pass = args[1], args[2]
		default:
			return Err("ERR wrong number of arguments for 'auth' command")
		}
		if want, ok := users[user]; !ok || want != pass {
			return Err("WRONGPASS invalid username-password pair or user is disabled.")
		}
		c.User = user
		return Status("OK")
	case "ASKING":
		c.Asking = true
		return Status("OK")
	case "CLIENT":
		return Status("OK")
	case "CLUSTER":
		if slots == nil {
			return Err("ERR This instance has cluster support disabled")
		}
		var rows [][]byte
		for _, r := range slots {
			host, port, _ := net.SplitHostPort(r.Addr)
			p, _ := strconv.Atoi(port)
			rows = append(rows, Array(Int(int64(r.From)), Int(int64(r.To)), Array(Bulk(host), Int(int64(p)), Bulk("id"))))
		}
		return Array(rows...)
	case "GET":
		if len(args) != 2 {
			return Err("ERR wrong number of arguments for 'get' command")
		}
		if v, ok := s.Get(args[1]); ok {
			return Bulk(v)
		}
		return Null()
	case "SET":
		return s.set(args)
	case "DEL":
		s.mu.Lock()
		defer s.mu.Unlock()
		n := 0
		for _, k := range args[1:] {
			if _, ok := s.data[k]; ok {
				delete(s.data, k)
				n++
			}
		}
		return Int(int64(n))
	case "INCRBY":
		if len(args) != 3 {
			return Err("ERR wrong number of arguments for 'incrby' command")
		}
		by, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return Err("ERR value is not an integer or out of range")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		cur := int64(0)
		if v, ok := s.data[args[1]]; ok {
			if cur, err = strconv.ParseInt(v, 10, 64); err != nil {
				return Err("ERR value is not an integer or out of range")
			}
		}
		cur += by
		s.data[args[1]] = strconv.FormatInt(cur, 10)
		return Int(cur)
	case "MGET":
		var out [][]byte
		for _, k := range args[1:] {
			if v, ok := s.Get(k); ok {
				out = append(out, Bulk(v))
			} else {
				out = append(out, Null())
			}
		}
		return Array(out...)
	case "PUBLISH":
		if len(args) != 3 {
			return Err("ERR wrong number of arguments for 'publish' command")
		}
		return Int(int64(s.Publish(args[1], args[2])))
	case "SUBSCRIBE":
		var out []byte
		for i, ch := range args[1:] {
			subscribe(ch)
			out = append(out, Array(Bulk("subscribe"), Bulk(ch), Int(int64(i+1)))...)
		}
		return out
	}
	return Err(fmt.Sprintf("ERR unknown command '%s'", args[0]))
}

// set implements SET key value [EX seconds] [NX|XX].
func (s *Server) set(args []string) []byte {
	if len(args) < 3 {
		return Err("ERR wrong number of arguments for 'set' command")
	}
	nx, xx := false, false
	for i := 3; i < len(args); i++ {
		switch strings.ToUpper(args[i]) {
		case "NX":
			nx = true
		case "XX":
			xx = true
		case "EX":
			i++
			if i >= len(args) {
				return Err("ERR syntax error")
			}
			if n, err := strconv.Atoi(args[i]); err != nil || n <= 0 {
				return Err("ERR invalid expire time in 'set' command")
			}
		default:
			return Err("ERR syntax error")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, exists := s.data[args[1]]
	if (nx && exists) || (xx && !exists) {
		return Null()
	}
	s.data[args[1]] = args[2]
	return Status("OK")
}

// readCommand reads one RESP array of bulk strings.
func readCommand(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if len(line) < 4 || line[0] != '*' {
		return nil, errors.New("fakeresp: expected an array")
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil || n < 1 {
		return nil, errors.New("fakeresp: bad array length")
	}
	args := make([]string, n)
	for i := range args {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line[0] != '$' {
			return nil, errors.New("fakeresp: expected a bulk string")
		}
		l, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil || l < 0 {
			return nil, errors.New("fakeresp: bad bulk length")
		}
		buf := make([]byte, l+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		args[i] = string(buf[:l])
	}
	return args, nil
}

// Status encodes a simple string reply.
func Status(s string) []byte { return []byte("+" + s + "\r\n") }

// Err encodes an error reply.
func Err(s string) []byte { return []byte("-" + s + "\r\n") }

// Int encodes an integer reply.
func Int(n int64) []byte { return []byte(":" + strconv.FormatInt(n, 10) + "\r\n") }

// Bulk encodes a bulk string reply.
func Bulk(s string) []byte { return []byte("$" + strconv.Itoa(len(s)) + "\r\n" + s + "\r\n") }

// Null encodes a null bulk string.
func Null() []byte { return []byte("$-1\r\n") }

// Array encodes an array of encoded replies.
func Array(elems ...[]byte) []byte {
	out := []byte("*" + strconv.Itoa(len(elems)) + "\r\n")
	for _, e := range elems {
		out = append(out, e...)
	}
	return out
}
