// Tests for the vector load engine, against an in-process fake RESP server.
// The tests that run the engine against real Redis and DistCache containers
// (TestRun_AgainstRedis, TestRun_AgainstDistCache) are in docker_test.go.
package vector

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/loadproto"
)

// fakeServer is a RESP server answering each command (an array of bulk
// strings) with the reply its handler returns, and recording the commands.
type fakeServer struct {
	addr    string
	handler func(args []string) string

	mu   sync.Mutex
	cmds [][]string
}

// newFakeServer starts a fake server that stops when t ends.
func newFakeServer(t *testing.T, handler func(args []string) string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{addr: ln.Addr().String(), handler: handler}
	var wg sync.WaitGroup
	var conns sync.Map
	t.Cleanup(func() {
		ln.Close()
		conns.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Store(c, true)
			wg.Go(func() { f.serve(c) })
		}
	})
	return f
}

// serve answers commands on c until it closes.
func (f *fakeServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		args, err := readCommand(r)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.cmds = append(f.cmds, args)
		f.mu.Unlock()
		if _, err := io.WriteString(c, f.handler(args)); err != nil {
			return
		}
	}
}

// commands returns the commands received so far.
func (f *fakeServer) commands() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cmds)
}

// readCommand reads one RESP array of bulk strings.
func readCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("not an array: %q", line)
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return nil, err
	}
	args := make([]string, n)
	for i := range args {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil {
			return nil, err
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		args[i] = string(b[:size])
	}
	return args, nil
}

// bulkArray encodes names as a RESP array of bulk strings.
func bulkArray(names ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(names))
	for _, s := range names {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(s), s)
	}
	return b.String()
}

// recorder collects emitted messages; emit is safe for concurrent use.
type recorder struct {
	mu   sync.Mutex
	msgs []loadproto.Message
}

func (r *recorder) emit(m loadproto.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
}

func (r *recorder) all() []loadproto.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.msgs)
}

func TestPercentile(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 100; i++ {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	for _, c := range []struct {
		p    float64
		want time.Duration
	}{{0.50, 50 * time.Millisecond}, {0.99, 99 * time.Millisecond}, {0, time.Millisecond}, {1, 100 * time.Millisecond}} {
		if got := Percentile(d, c.p); got != c.want {
			t.Errorf("Percentile(1..100ms, %g) = %s, want %s", c.p, got, c.want)
		}
	}
	if got := Percentile(nil, 0.5); got != 0 {
		t.Errorf("Percentile(empty) = %s, want 0", got)
	}
}

func TestSearch_SampleWindows(t *testing.T) {
	srv := newFakeServer(t, func(args []string) string {
		time.Sleep(time.Millisecond)
		return bulkArray("e0")
	})
	o := Options{Addr: srv.addr, Key: "k", K: 1, Queries: [][]float32{{1, 2}, {3, 4}}, Duration: 2500 * time.Millisecond}
	var rec recorder
	res, err := Search(context.Background(), o, 2, rec.emit)
	if err != nil {
		t.Fatal(err)
	}
	msgs := rec.all()
	if len(msgs) != 2 {
		t.Fatalf("got %d samples, want 2: %+v", len(msgs), msgs)
	}
	for i, m := range msgs {
		if m.Type != loadproto.TypeSample || m.Second != i+1 || m.Ops <= 0 || m.Clients != 2 {
			t.Errorf("sample %d = %+v, want type sample, second %d, ops > 0, clients 2", i, m, i+1)
		}
	}
	if res.Type != loadproto.TypeResult || res.Phase != loadproto.PhaseSearch || res.QPS <= 0 || res.Clients != 2 {
		t.Errorf("result = %+v, want a search result with QPS > 0 for 2 clients", res)
	}
	if sum := msgs[0].Ops + msgs[1].Ops; res.Ops <= sum {
		t.Errorf("result ops %d not above the two samples' %d: the partial third second is missing", res.Ops, sum)
	}
}

func TestSearch_ErrorRepliesCounted(t *testing.T) {
	srv := newFakeServer(t, func(args []string) string { return "-ERR key not found\r\n" })
	o := Options{Addr: srv.addr, Key: "k", K: 1, Queries: [][]float32{{1}}, Duration: 1100 * time.Millisecond}
	var rec recorder
	res, err := Search(context.Background(), o, 1, rec.emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Errors == 0 || res.Ops != 0 {
		t.Errorf("result = %+v, want errors > 0 and ops 0", res)
	}
}

func TestSearch_Cancel(t *testing.T) {
	srv := newFakeServer(t, func(args []string) string {
		time.Sleep(10 * time.Millisecond)
		return bulkArray("e0")
	})
	o := Options{Addr: srv.addr, Key: "k", K: 1, Queries: [][]float32{{1}}, Duration: time.Minute}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Search(ctx, o, 2, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Search took %s after cancellation", took)
	}
}

func TestRecall_Math(t *testing.T) {
	srv := newFakeServer(t, func(args []string) string { return bulkArray("e0", "e1") })
	o := Options{
		Addr: srv.addr, Key: "k", K: 2, EFSearch: 50,
		Queries: [][]float32{{1}, {2}},
		Truth:   [][]int32{{0, 5}, {1, 0}},
	}
	got, err := Recall(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0.75 {
		t.Errorf("Recall = %g, want 0.75", got)
	}
	for _, c := range srv.commands() {
		if slices.Contains(c, "TRUTH") {
			t.Errorf("Recall sent TRUTH: %q", c)
		}
		if want := []string{"VSIM", "k", "FP32"}; !slices.Equal(c[:3], want) || !slices.Equal(c[4:], []string{"COUNT", "2", "EF", "50"}) {
			t.Errorf("command %q, want VSIM k FP32 <blob> COUNT 2 EF 50", c)
		}
	}
}

// vectorStore is a fake server handler keeping VADD element names, so VCARD
// answers the number added.
type vectorStore struct {
	mu    sync.Mutex
	names map[string]bool
}

func (s *vectorStore) handle(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch strings.ToUpper(args[0]) {
	case "DEL":
		s.names = map[string]bool{}
		return ":0\r\n"
	case "VADD":
		s.names[args[4]] = true
		return ":1\r\n"
	case "VCARD":
		return ":" + strconv.Itoa(len(s.names)) + "\r\n"
	case "VSIM":
		return bulkArray("e0", "e1", "e2")
	}
	return "-ERR unknown command\r\n"
}

func TestIngest_Args(t *testing.T) {
	store := &vectorStore{}
	srv := newFakeServer(t, store.handle)
	base := [][]float32{{1, 0}, {0, 1}, {1, 1}, {2, 1}, {1, 2}}
	o := Options{Addr: srv.addr, Key: "vk", Quant: "BIN", K: 1, EFBuild: 200, M: 16, Loaders: 3, Base: base}
	var progress []int
	res, err := Ingest(context.Background(), o, func(done int) { progress = append(progress, done) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Took <= 0 || res.CatchUp != 0 {
		t.Errorf("took %s, catch-up %s; want > 0 and 0 without replicas", res.Took, res.CatchUp)
	}
	if len(progress) == 0 || progress[len(progress)-1] != len(base) {
		t.Errorf("progress %v, want a last call with %d", progress, len(base))
	}
	cmds := srv.commands()
	if !slices.Equal(cmds[0], []string{"DEL", "vk"}) {
		t.Errorf("first command %q, want DEL vk", cmds[0])
	}
	if last := cmds[len(cmds)-1]; !slices.Equal(last, []string{"VCARD", "vk"}) {
		t.Errorf("last command %q, want VCARD vk", last)
	}
	var names []string
	for _, c := range cmds[1 : len(cmds)-1] {
		if len(c) != 11 || c[0] != "VADD" || c[1] != "vk" || c[2] != "FP32" || len(c[3]) != 8 ||
			!slices.Equal(c[5:], []string{"CAS", "BIN", "EF", "200", "M", "16"}) {
			t.Errorf("command %q, want VADD vk FP32 <8 bytes> e<i> CAS BIN EF 200 M 16", c)
			continue
		}
		names = append(names, c[4])
	}
	slices.Sort(names)
	if want := []string{"e0", "e1", "e2", "e3", "e4"}; !slices.Equal(names, want) {
		t.Errorf("elements %v, want %v", names, want)
	}
}

func TestIngest_VCARDMismatch(t *testing.T) {
	// Every reply is :1, so VCARD reports one vector for two added.
	srv := newFakeServer(t, func(args []string) string { return ":1\r\n" })
	o := Options{Addr: srv.addr, Key: "vk", Quant: "Q8", K: 1, Loaders: 1, Base: [][]float32{{1}, {2}}}
	if _, err := Ingest(context.Background(), o, nil); err == nil || !strings.Contains(err.Error(), "VCARD") {
		t.Errorf("err = %v, want a VCARD mismatch", err)
	}
}

func TestRun_ErrorMessage(t *testing.T) {
	srv := newFakeServer(t, func(args []string) string { return "-ERR boom\r\n" })
	o := Options{Addr: srv.addr, Key: "vk", Quant: "Q8", K: 1, Loaders: 1, Base: [][]float32{{1}},
		Queries: [][]float32{{1}}, Truth: [][]int32{{0}}, Clients: []int{1}, Duration: time.Second}
	var rec recorder
	if err := Run(context.Background(), o, rec.emit); err == nil {
		t.Fatal("Run succeeded against a server that fails every command")
	}
	msgs := rec.all()
	if len(msgs) == 0 || msgs[len(msgs)-1].Type != loadproto.TypeError || !strings.Contains(msgs[len(msgs)-1].Err, "boom") {
		t.Errorf("messages %+v, want a last error message naming the reply", msgs)
	}
}

func TestCommand_Synthetic(t *testing.T) {
	store := &vectorStore{}
	srv := newFakeServer(t, store.handle)
	var stdout, stderr bytes.Buffer
	code := Command([]string{"--addr", srv.addr, "--n", "50", "--dims", "8", "--k", "3",
		"--clients", "1,2", "--duration", "1s", "--recall-queries", "5"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr.String(), stdout.String())
	}
	var phases []string
	err := loadproto.Decode(&stdout, func(m loadproto.Message) error {
		switch m.Type {
		case loadproto.TypeError:
			t.Errorf("error message: %s", m.Err)
		case loadproto.TypeResult:
			phases = append(phases, fmt.Sprintf("%s/%d", m.Phase, m.Clients))
			if m.Phase == loadproto.PhaseRecall && (m.Recall < 0 || m.Recall > 1) {
				t.Errorf("recall %g, want in [0,1]", m.Recall)
			}
			if m.Phase == loadproto.PhaseSearch && m.QPS <= 0 {
				t.Errorf("search result %+v, want QPS > 0", m)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ingest/0", "recall/0", "search/1", "search/2"}; !slices.Equal(phases, want) {
		t.Errorf("results %v, want %v", phases, want)
	}
}

func TestCommand_BadArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Command([]string{"--clients", "1"}, &stdout, &stderr); code != 2 {
		t.Errorf("no --addr: exit %d, want 2", code)
	}
	if code := Command([]string{"--addr", "x:1", "--clients", "1,0"}, &stdout, &stderr); code != 2 {
		t.Errorf("client count 0: exit %d, want 2", code)
	}
	if code := Command([]string{"--addr", "x:1", "--dataset", "/nonexistent-lab-dataset"}, &stdout, &stderr); code != 1 {
		t.Errorf("missing dataset: exit %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), `"type":"error"`) {
		t.Errorf("stdout %q, want an error message", stdout.String())
	}
}

// infoBulk is an INFO reply carrying field:value.
func infoBulk(field string, value int) string {
	body := fmt.Sprintf("# Replication\r\n%s:%d\r\n", field, value)
	return fmt.Sprintf("$%d\r\n%s\r\n", len(body), body)
}

func TestRun_CatchUpWithReplicas(t *testing.T) {
	store := &vectorStore{}
	primary := newFakeServer(t, func(args []string) string {
		if strings.EqualFold(args[0], "INFO") {
			return infoBulk("master_repl_offset", 300)
		}
		return store.handle(args)
	})
	var reads sync.Mutex
	offset := 0
	replica := newFakeServer(t, func(args []string) string {
		reads.Lock()
		defer reads.Unlock()
		offset += 100
		return infoBulk("slave_repl_offset", offset)
	})
	o := Options{Addr: primary.addr, Key: "vk", Quant: "Q8", K: 1, Loaders: 2,
		Base: [][]float32{{1}, {2}, {3}}, Queries: [][]float32{{1}}, Truth: [][]int32{{0}},
		Clients: []int{1}, Duration: time.Second, Replicas: []string{replica.addr}}
	var rec recorder
	if err := Run(context.Background(), o, rec.emit); err != nil {
		t.Fatal(err)
	}
	msgs := rec.all()
	var phases []string
	for _, m := range msgs {
		if m.Type == loadproto.TypeResult {
			phases = append(phases, m.Phase)
		}
	}
	if want := []string{"ingest", "catchup", "recall", "search"}; !slices.Equal(phases, want) {
		t.Fatalf("result phases %q, want %q", phases, want)
	}
	for _, m := range msgs {
		if m.Phase == loadproto.PhaseCatchUp && m.CatchUpMs <= 0 {
			t.Errorf("catch-up result %+v, want CatchUpMs > 0", m)
		}
	}
	if n := len(replica.commands()); n != 3 {
		t.Errorf("replica read %d times, want 3 (100, 200, 300)", n)
	}
	// The catch-up is read before VCARD, right after the VADDs.
	cmds := primary.commands()
	i := slices.IndexFunc(cmds, func(c []string) bool { return c[0] == "INFO" })
	if i < 1 || i+1 >= len(cmds) || cmds[i+1][0] != "VCARD" || cmds[i-1][0] != "VADD" {
		t.Errorf("primary commands %q: want INFO between the last VADD and VCARD", cmds)
	}
}

func TestSplitAddrs(t *testing.T) {
	if got := SplitAddrs(" a:1, ,b:2 "); !slices.Equal(got, []string{"a:1", "b:2"}) {
		t.Errorf("SplitAddrs = %q", got)
	}
	if got := SplitAddrs(""); got != nil {
		t.Errorf("SplitAddrs(\"\") = %q, want nil", got)
	}
}
