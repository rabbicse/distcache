// Tests for the --null-replica mode: attaching, ACKs, framing and the flag.

package main

import (
	"bufio"
	"bytes"
	"context"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestNullReplica_AttachesAndAcks checks that two null replicas come online,
// acknowledge writes so WAIT 2 succeeds, and report the bytes they read.
func TestNullReplica_AttachesAndAcks(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		stats NullReplicaStats
		err   error
	}
	done := make(chan result, 1)
	var log bytes.Buffer
	go func() {
		s, err := RunNullReplicas(ctx, NullReplicaConfig{Addr: addr, Replicas: 2}, &log)
		done <- result{s, err}
	}()

	c := testutil.MustDial(t, addr)
	defer func() { _ = c.Close() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		info := c.DoS("INFO", "replication")
		if strings.Count(info, "state=online") == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replicas never came online:\n%s", info)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 100; i++ {
		c.DoS("SET", "k", "v")
	}
	if got := c.DoS("WAIT", "2", "2000"); got != ":2" {
		t.Fatalf("WAIT 2 2000 = %q, want :2", got)
	}
	cancel()
	r := <-done
	if r.err != nil {
		t.Fatalf("RunNullReplicas: %v", r.err)
	}
	if r.stats.Bytes <= 0 {
		t.Errorf("Bytes = %d, want > 0", r.stats.Bytes)
	}
}

// TestNullReplica_SkipsKeepaliveNewlines checks, against a fake master, that
// a null replica skips the keepalive newlines before the snapshot and ACKs
// the offset of the stream after it (14 bytes: one PING).
func TestNullReplica_SkipsKeepaliveNewlines(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	got := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		br := bufio.NewReader(conn)
		if _, err := br.ReadString('\n'); err != nil { // PSYNC array header
			return
		}
		// Drain the rest of the PSYNC command (three bulk strings).
		for i := 0; i < 6; i++ {
			if _, err := br.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = conn.Write([]byte("+FULLRESYNC x 0\r\n\n\n$3\r\nabc*1\r\n$4\r\nPING\r\n"))
		for {
			var sb strings.Builder
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			sb.WriteString(line)
			if strings.HasPrefix(line, "*3") {
				for i := 0; i < 6; i++ {
					l, err := br.ReadString('\n')
					if err != nil {
						return
					}
					sb.WriteString(l)
				}
				got <- sb.String()
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		_, _ = RunNullReplicas(ctx, NullReplicaConfig{Addr: ln.Addr().String(), Replicas: 1}, &bytes.Buffer{})
	}()
	select {
	case s := <-got:
		want := "*3\r\n$8\r\nREPLCONF\r\n$3\r\nACK\r\n$2\r\n14\r\n"
		if s != want {
			t.Fatalf("ack = %q, want %q", s, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no REPLCONF ACK 14 within 2s")
	}
}

// TestRealMain_NullReplicaFlag checks that --null-replica runs for the given
// duration and prints one null-replica CSV line.
func TestRealMain_NullReplicaFlag(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	var out, errOut bytes.Buffer
	args := append(serverArgs(t, addr), "--null-replica", "1", "--duration", "300ms")
	if err := realMain(args, &out, &errOut); err != nil {
		t.Fatalf("realMain: %v", err)
	}
	if !regexp.MustCompile(`^null-replica,\d+\n$`).MatchString(out.String()) {
		t.Fatalf("stdout = %q", out.String())
	}
}
