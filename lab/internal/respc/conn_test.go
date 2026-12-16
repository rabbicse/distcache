// Tests for the RESP client against a fake TCP server that answers fixed
// bytes.
package respc

import (
	"bufio"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeServer accepts one connection on a loopback port, hands every
// request's raw bytes to handle and writes back what handle returns.
func fakeServer(t *testing.T, handle func(req []byte) []byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		for {
			req, err := readRequest(r)
			if err != nil {
				return
			}
			if _, err := c.Write(handle(req)); err != nil {
				return
			}
		}
	}()
	return ln.Addr().String()
}

// readRequest reads one RESP array of bulk strings and returns its raw bytes.
func readRequest(r *bufio.Reader) ([]byte, error) {
	var raw []byte
	head, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	raw = append(raw, head...)
	n, err := strconv.Atoi(strings.TrimSuffix(head[1:], "\r\n"))
	if err != nil {
		return nil, err
	}
	for range n {
		l, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		raw = append(raw, l...)
		size, err := strconv.Atoi(strings.TrimSuffix(l[1:], "\r\n"))
		if err != nil {
			return nil, err
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		raw = append(raw, b...)
	}
	return raw, nil
}

func TestConn_Replies(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		want  []string
	}{
		{"simple", "+OK\r\n", []string{"OK"}},
		{"integer", ":5\r\n", []string{"5"}},
		{"bulk", "$3\r\nfoo\r\n", []string{"foo"}},
		{"array", "*2\r\n$1\r\na\r\n$1\r\nb\r\n", []string{"a", "b"}},
		{"nested", "*2\r\n*1\r\n$1\r\na\r\n$1\r\nb\r\n", []string{"a", "b"}},
		{"null bulk", "$-1\r\n", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := fakeServer(t, func([]byte) []byte { return []byte(tc.reply) })
			c, err := Dial(addr, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			got, err := c.Do(Words("PING")...)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("error", func(t *testing.T) {
		replies := []string{"-ERR x\r\n", "+OK\r\n"}
		i := 0
		addr := fakeServer(t, func([]byte) []byte {
			r := replies[i]
			i++
			return []byte(r)
		})
		c, err := Dial(addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, err = c.Do(Words("PING")...)
		var re Error
		if !errors.As(err, &re) || err.Error() != "ERR x" {
			t.Fatalf("err = %v (%T), want respc.Error \"ERR x\"", err, err)
		}
		// The connection stays usable after an error reply.
		got, err := c.Do(Words("PING")...)
		if err != nil || !slices.Equal(got, []string{"OK"}) {
			t.Fatalf("after error: got %q, %v", got, err)
		}
	})
}

func TestConn_SendsRESP(t *testing.T) {
	reqs := make(chan string, 1)
	addr := fakeServer(t, func(req []byte) []byte {
		reqs <- string(req)
		return []byte("+OK\r\n")
	})
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Do(Words("SET", "k", "v")...); err != nil {
		t.Fatal(err)
	}
	want := "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n"
	if got := <-reqs; got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

func TestConn_RejectsBadLengths(t *testing.T) {
	cases := map[string]string{
		"huge bulk":        "$9223372036854775807\r\n",
		"4 GB bulk":        "$4000000000\r\n",
		"just over cap":    "$536870913\r\n",
		"negative bulk":    "$-2\r\n",
		"no CRLF":          "$3\r\nfooxx",
		"huge array":       "*9223372036854775807\r\n",
		"negative array":   "*-5\r\n",
		"array over limit": "*16777217\r\n",
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			addr := fakeServer(t, func([]byte) []byte { return []byte(reply) })
			c, err := Dial(addr, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if got, err := c.Do(Words("PING")...); err == nil {
				t.Fatalf("got %q, want an error", got)
			}
		})
	}
}

func TestConn_NullArray(t *testing.T) {
	addr := fakeServer(t, func([]byte) []byte { return []byte("*-1\r\n") })
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.Do(Words("PING")...)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %q, %v; want an empty answer", got, err)
	}
}
