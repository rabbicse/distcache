// Replica-apply mode: turn a target server into a replica of a fake master run
// by the bench, then time how fast it applies a burst of SET commands.

package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// ReplicaApplyConfig configures RunReplicaApply.
type ReplicaApplyConfig struct {
	Addr     string        // target server, host:port
	Listen   string        // fake master listen address; default 127.0.0.1:0
	Commands int           // number of SET commands in the burst
	KeySpace int           // keys are key:<i % KeySpace>; zero means key:<i>
	DataSize int           // value size in bytes
	Format   string        // snapshot format: auto, dcsnap or rdb
	Timeout  time.Duration // bound for each wait; default 30 s
}

// ReplicaApplyResult reports the measured apply rate.
type ReplicaApplyResult struct {
	Commands       int     // commands in the burst
	Bytes          int64   // replication stream bytes in the burst
	Seconds        float64 // time from first write to the covering ACK
	CommandsPerSec float64
}

// emptySnapshot returns the empty full-sync payload for format (dcsnap or rdb).
func emptySnapshot(format string) ([]byte, error) {
	switch format {
	case "dcsnap":
		var buf bytes.Buffer
		enc := storage.NewEncoder(&buf)
		if err := enc.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	case "rdb":
		return append([]byte("REDIS0009\xff"), make([]byte, 8)...), nil
	}
	return nil, fmt.Errorf("replica-apply: unknown snapshot format %q", format)
}

// buildBurst returns the RESP encoding of the SET burst.
func buildBurst(cfg ReplicaApplyConfig) []byte {
	val := strings.Repeat("x", cfg.DataSize)
	var b bytes.Buffer
	for i := 0; i < cfg.Commands; i++ {
		n := i
		if cfg.KeySpace > 0 {
			n = i % cfg.KeySpace
		}
		key := "key:" + strconv.Itoa(n)
		_, _ = fmt.Fprintf(&b, "*3\r\n$3\r\nSET\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n", len(key), key, len(val), val)
	}
	return b.Bytes()
}

// readCommand reads one RESP array of bulk strings, as a replica sends.
func readCommand(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, nil
	}
	if line[0] != '*' {
		return []string{line}, nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, fmt.Errorf("replica-apply: bad command header %q", line)
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		h, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		l, err := strconv.Atoi(strings.TrimRight(h, "\r\n")[1:])
		if err != nil {
			return nil, fmt.Errorf("replica-apply: bad bulk header %q", h)
		}
		buf := make([]byte, l+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:l]))
	}
	return args, nil
}

// controlDo sends one command on the control connection and returns the
// reply: the status or error line, or the payload of a bulk string.
func controlDo(conn net.Conn, br *bufio.Reader, timeout time.Duration, args ...string) (string, error) {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		_, _ = fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(conn, b.String()); err != nil {
		return "", err
	}
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "$") {
		n, err := strconv.Atoi(line[1:])
		if err != nil || n < 0 {
			return "", nil
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(br, buf); err != nil {
			return "", err
		}
		return string(buf[:n]), nil
	}
	if strings.HasPrefix(line, "-") {
		return "", fmt.Errorf("replica-apply: %s: %s", args[0], line[1:])
	}
	return line, nil
}

// RunReplicaApply makes the server at cfg.Addr a replica of a fake master,
// sends it a burst of cfg.Commands SETs followed by REPLCONF GETACK *, and
// times the burst until the replica ACKs an offset covering all of it. The
// target is returned to master (REPLICAOF NO ONE) before returning.
func RunReplicaApply(cfg ReplicaApplyConfig) (ReplicaApplyResult, error) {
	var res ReplicaApplyResult
	if cfg.Commands <= 0 {
		return res, errors.New("replica-apply: need at least one command")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:0"
	}
	if cfg.Format == "" {
		cfg.Format = "auto"
	}
	burst := buildBurst(cfg)
	getack := []byte("*3\r\n$8\r\nREPLCONF\r\n$6\r\nGETACK\r\n$1\r\n*\r\n")

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return res, err
	}
	defer func() { _ = ln.Close() }()

	ctl, err := net.DialTimeout("tcp", cfg.Addr, cfg.Timeout)
	if err != nil {
		return res, err
	}
	defer func() { _ = ctl.Close() }()
	cbr := bufio.NewReader(ctl)

	if cfg.Format == "auto" {
		info, err := controlDo(ctl, cbr, cfg.Timeout, "INFO", "server")
		if err != nil {
			return res, err
		}
		cfg.Format = "rdb"
		if strings.Contains(info, "distcache_version:") {
			cfg.Format = "dcsnap"
		}
	}
	payload, err := emptySnapshot(cfg.Format)
	if err != nil {
		return res, err
	}

	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return res, err
	}
	if _, err := controlDo(ctl, cbr, cfg.Timeout, "REPLICAOF", host, port); err != nil {
		return res, err
	}
	defer func() { _, _ = controlDo(ctl, cbr, cfg.Timeout, "REPLICAOF", "NO", "ONE") }()

	// Accept the replica and serve its handshake; acks carries each ACK offset.
	type accepted struct {
		conn net.Conn
		err  error
	}
	acc := make(chan accepted, 1)
	go func() {
		_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(cfg.Timeout))
		c, err := ln.Accept()
		acc <- accepted{c, err}
	}()
	var a accepted
	select {
	case a = <-acc:
	case <-time.After(cfg.Timeout + time.Second):
		return res, errors.New("replica-apply: timed out waiting for the replica to connect")
	}
	if a.err != nil {
		return res, a.err
	}
	conn := a.conn
	defer func() { _ = conn.Close() }()

	synced := make(chan struct{})
	acks := make(chan int64, 64)
	readErr := make(chan error, 1)
	go func() {
		br := bufio.NewReaderSize(conn, 64<<10)
		replid := make([]byte, 20)
		_, _ = rand.Read(replid)
		isSynced := false
		for {
			args, err := readCommand(br)
			if err != nil {
				readErr <- err
				return
			}
			if len(args) == 0 {
				continue
			}
			var reply string
			switch strings.ToUpper(args[0]) {
			case "PING":
				reply = "+PONG\r\n"
			case "PSYNC":
				reply = fmt.Sprintf("+FULLRESYNC %s 0\r\n$%d\r\n%s", hex.EncodeToString(replid), len(payload), payload)
				if _, err := io.WriteString(conn, reply); err != nil {
					readErr <- err
					return
				}
				if !isSynced {
					isSynced = true
					close(synced)
				}
				continue
			case "REPLCONF":
				if len(args) >= 3 && strings.EqualFold(args[1], "ACK") {
					if n, err := strconv.ParseInt(args[2], 10, 64); err == nil {
						select {
						case acks <- n:
						default:
						}
					}
					continue
				}
				reply = "+OK\r\n"
			default:
				reply = "+OK\r\n"
			}
			if _, err := io.WriteString(conn, reply); err != nil {
				readErr <- err
				return
			}
		}
	}()

	deadline := time.Now().Add(cfg.Timeout)
	select {
	case <-synced:
	case err := <-readErr:
		return res, fmt.Errorf("replica-apply: handshake: %w", err)
	case <-time.After(cfg.Timeout):
		return res, errors.New("replica-apply: timed out waiting for PSYNC")
	}
	for {
		info, err := controlDo(ctl, cbr, cfg.Timeout, "INFO", "replication")
		if err != nil {
			return res, err
		}
		if strings.Contains(info, "master_link_status:up") {
			break
		}
		if time.Now().After(deadline) {
			return res, errors.New("replica-apply: timed out waiting for master_link_status:up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	total := int64(len(burst))
	start := time.Now()
	bw := bufio.NewWriterSize(conn, 1<<20)
	_, _ = bw.Write(burst)
	_, _ = bw.Write(getack)
	if err := bw.Flush(); err != nil {
		return res, err
	}
	timeout := time.After(cfg.Timeout)
	for {
		select {
		case n := <-acks:
			if n < total {
				continue
			}
			res.Seconds = time.Since(start).Seconds()
			res.Commands = cfg.Commands
			res.Bytes = total
			res.CommandsPerSec = float64(cfg.Commands) / res.Seconds
			return res, nil
		case err := <-readErr:
			return res, fmt.Errorf("replica-apply: waiting for ACK: %w", err)
		case <-timeout:
			return res, errors.New("replica-apply: timed out waiting for the covering ACK")
		}
	}
}
