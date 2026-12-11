// Tests for -c: following -MOVED and -ASK against small fake RESP servers.

package cli

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// fakeNode is a minimal RESP server whose replies come from handler. The
// handler gets the command words and whether the connection sent ASKING
// since its previous command.
type fakeNode struct {
	ln      net.Listener
	mu      sync.Mutex
	seen    []string
	handler func(n *fakeNode, args []string, asking bool) string
}

// startFakeNode listens on a random loopback port.
func startFakeNode(t *testing.T, handler func(n *fakeNode, args []string, asking bool) string) *fakeNode {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := &fakeNode{ln: ln, handler: handler}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serve(c)
		}
	}()
	return n
}

// addr returns the node's host:port.
func (n *fakeNode) addr() string { return n.ln.Addr().String() }

// commands returns the commands received so far, joined by spaces.
func (n *fakeNode) commands() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.seen...)
}

// serve answers one connection until it closes.
func (n *fakeNode) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := resp.NewReader(c, 4096)
	asking := false
	for {
		args, err := r.ReadCommand()
		if err != nil {
			return
		}
		words := make([]string, len(args))
		for i, a := range args {
			words[i] = string(a)
		}
		n.mu.Lock()
		n.seen = append(n.seen, strings.Join(words, " "))
		n.mu.Unlock()
		if strings.EqualFold(words[0], "ASKING") {
			asking = true
			_, _ = c.Write([]byte("+OK\r\n"))
			continue
		}
		reply := n.handler(n, words, asking)
		asking = false
		_, _ = c.Write([]byte(reply))
	}
}

// bulk encodes s as a bulk string.
func bulk(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

func TestClusterMoved(t *testing.T) {
	b := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		return bulk("value-from-b")
	})
	a := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		return "-MOVED 3999 " + b.addr() + "\r\n"
	})

	r := runCLI(t, a.addr(), "", "-c", "GET", "k")
	if r.status != 0 || r.stdout != "value-from-b\n" || r.stderr != "" {
		t.Errorf("one-shot -c: %+v", r)
	}
	if got := b.commands(); len(got) != 1 || got[0] != "GET k" {
		t.Errorf("node B saw %q", got)
	}

	// Without -c the redirection is just an error reply.
	r = runCLI(t, a.addr(), "", "GET", "k")
	if !strings.HasPrefix(r.stdout, "MOVED 3999 ") {
		t.Errorf("without -c: %+v", r)
	}
}

func TestClusterAsk(t *testing.T) {
	b := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		if !asking {
			return "-ERR missing ASKING\r\n"
		}
		return bulk("asked")
	})
	a := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		return "-ASK 100 " + b.addr() + "\r\n"
	})
	r := runCLI(t, a.addr(), "", "-c", "GET", "k")
	if r.status != 0 || r.stdout != "asked\n" {
		t.Errorf("one-shot -c ASK: %+v", r)
	}
	if got := b.commands(); len(got) != 2 || got[0] != "ASKING" || got[1] != "GET k" {
		t.Errorf("node B saw %q", got)
	}
}

func TestClusterInteractiveMessage(t *testing.T) {
	b := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string { return bulk("v") })
	a := startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		return "-MOVED 12182 " + b.addr() + "\r\n"
	})
	r := runCLI(t, a.addr(), "GET k\nGET k\n", "-c")
	want := "-> Redirected to slot [12182] located at " + b.addr() + "\nv\nv\n"
	if r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
	// The second GET went straight to B: the client stays on the new node.
	if got := b.commands(); len(got) != 2 {
		t.Errorf("node B saw %q", got)
	}
	if got := a.commands(); len(got) != 1 {
		t.Errorf("node A saw %q", got)
	}
}

func TestClusterRedirectLimit(t *testing.T) {
	var self *fakeNode
	self = startFakeNode(t, func(n *fakeNode, args []string, asking bool) string {
		return "-MOVED 1 " + self.addr() + "\r\n"
	})
	r := runCLI(t, self.addr(), "", "-c", "GET", "k")
	if !strings.HasPrefix(r.stdout, "MOVED 1 ") {
		t.Errorf("stdout %q", r.stdout)
	}
	if got := len(self.commands()); got != maxRedirects+1 {
		t.Errorf("node saw %d commands, want %d", got, maxRedirects+1)
	}
}

func TestParseRedirect(t *testing.T) {
	tests := []struct {
		in   string
		want redirect
		ok   bool
	}{
		{"MOVED 3999 127.0.0.1:6381", redirect{slot: 3999, host: "127.0.0.1", port: 6381}, true},
		{"ASK 7 node-1.example:7000", redirect{ask: true, slot: 7, host: "node-1.example", port: 7000}, true},
		{"MOVED 1 [::1]:7000", redirect{slot: 1, host: "::1", port: 7000}, true},
		{"MOVED 1 :7000", redirect{slot: 1, port: 7000}, true},
		{"MOVED x 1.2.3.4:5", redirect{}, false},
		{"ERR something", redirect{}, false},
		{"MOVED 1", redirect{}, false},
	}
	for _, tt := range tests {
		got, ok := parseRedirect(resp.Value{Type: '-', Str: []byte(tt.in)})
		if ok != tt.ok || got != tt.want {
			t.Errorf("%q: got %+v %v, want %+v %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}
