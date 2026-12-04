// Null-replica mode: attach replicas that discard the replication stream and
// ACK every second, so master throughput can be measured with N replicas.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// NullReplicaConfig configures RunNullReplicas.
type NullReplicaConfig struct {
	Addr     string        // master address, host:port
	Replicas int           // number of replica connections to attach
	Duration time.Duration // stop after this long; zero runs until ctx is done
}

// NullReplicaStats reports what the null replicas consumed.
type NullReplicaStats struct {
	Bytes int64 // replication stream bytes discarded, all replicas
}

// RunNullReplicas attaches cfg.Replicas replicas to the master, each of which
// discards the snapshot and the replication stream and ACKs its offset once a
// second. It writes "null-replica: N online" to log once every replica has
// received its snapshot, and returns when ctx is done or cfg.Duration elapses.
func RunNullReplicas(ctx context.Context, cfg NullReplicaConfig, log io.Writer) (NullReplicaStats, error) {
	if cfg.Replicas <= 0 {
		return NullReplicaStats{}, errors.New("null-replica: need at least one replica")
	}
	if cfg.Duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.Duration)
		defer cancel()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		total  atomic.Int64
		online sync.WaitGroup
		wg     sync.WaitGroup
		errCh  = make(chan error, cfg.Replicas)
	)
	online.Add(cfg.Replicas)
	for i := 0; i < cfg.Replicas; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runNullReplica(ctx, cfg.Addr, &total, &online); err != nil && ctx.Err() == nil {
				errCh <- err
				cancel()
			}
		}()
	}
	go func() {
		online.Wait()
		if ctx.Err() == nil {
			_, _ = fmt.Fprintf(log, "null-replica: %d online\n", cfg.Replicas)
		}
	}()
	wg.Wait()
	stats := NullReplicaStats{Bytes: total.Load()}
	select {
	case err := <-errCh:
		return stats, err
	default:
		return stats, nil
	}
}

// runNullReplica runs one replica connection until ctx is done or the
// connection fails. It calls online.Done exactly once, even on early failure.
func runNullReplica(ctx context.Context, addr string, total *atomic.Int64, online *sync.WaitGroup) (err error) {
	signalled := false
	defer func() {
		if !signalled {
			online.Done()
		}
	}()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if _, err := io.WriteString(conn, "*3\r\n$5\r\nPSYNC\r\n$1\r\n?\r\n$2\r\n-1\r\n"); err != nil {
		return err
	}
	br := bufio.NewReaderSize(conn, 256<<10)

	line, err := readNonEmptyLine(br)
	if err != nil {
		return err
	}
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "+FULLRESYNC" {
		return fmt.Errorf("null-replica: unexpected PSYNC reply %q", line)
	}
	offset, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return fmt.Errorf("null-replica: bad FULLRESYNC offset %q", fields[2])
	}
	hdr, err := readNonEmptyLine(br)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(hdr, "$") {
		return fmt.Errorf("null-replica: unexpected snapshot header %q", hdr)
	}
	n, err := strconv.ParseInt(hdr[1:], 10, 64)
	if err != nil || n < 0 {
		return fmt.Errorf("null-replica: bad snapshot length %q", hdr)
	}
	if _, err := io.CopyN(io.Discard, br, n); err != nil {
		return err
	}
	signalled = true
	online.Done()

	var counted atomic.Int64
	ackDone := make(chan struct{})
	defer func() { <-ackDone }()
	ackCtx, stopAck := context.WithCancel(ctx)
	defer stopAck()
	go func() {
		defer close(ackDone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ackCtx.Done():
				return
			case <-t.C:
				ack := strconv.FormatInt(offset+counted.Load(), 10)
				msg := "*3\r\n$8\r\nREPLCONF\r\n$3\r\nACK\r\n$" + strconv.Itoa(len(ack)) + "\r\n" + ack + "\r\n"
				if _, err := io.WriteString(conn, msg); err != nil {
					return
				}
			}
		}
	}()

	buf := make([]byte, 256<<10)
	for {
		m, err := br.Read(buf)
		counted.Add(int64(m))
		total.Add(int64(m))
		if err != nil {
			return err
		}
	}
}

// readNonEmptyLine reads one CRLF- or LF-terminated line, skipping empty
// lines (the master's keepalive newlines), and returns it without the
// terminator.
func readNonEmptyLine(br *bufio.Reader) (string, error) {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			return line, nil
		}
	}
}
