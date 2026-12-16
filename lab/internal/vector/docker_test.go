// Tests that run the vector engine against real Redis and DistCache servers
// deployed with deploy.Docker; each skips without LAB_DOCKER=1. The engine
// runs in a load container, as in production, because the test process
// cannot reach the run's bridge network.

package vector_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
	"github.com/rabbicse/distcache/lab/internal/loadproto"
)

// syntheticN is the number of synthetic vectors the tests load.
const syntheticN = 2000

// runAgainst deploys target in shape on CPU 0, runs the vector workload on
// a synthetic set from a load container on CPU 1, checks the messages (with
// a replica, a catch-up result measured over RESP) and the server's VCARD,
// and removes the run.
func runAgainst(t *testing.T, target deploy.TargetSpec, shape deploy.Shape) {
	labtest.NeedDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	socket := os.Getenv("DISTCACHE_LAB_DOCKER_SOCKET")
	if socket == "" {
		socket = config.DefaultDockerSocket
	}
	c := docker.New(socket)
	if _, err := c.Negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	d := deploy.NewDocker(c, config.Config{
		BinDir:     labtest.BuildBinaries(t),
		RedisImage: "redis:8.4",
		ServerCPUs: "0",
		LoadCPUs:   "1",
	})

	var b [4]byte
	_, _ = rand.Read(b[:])
	runID := "t" + hex.EncodeToString(b[:])
	t.Cleanup(func() {
		dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = d.Down(dctx, runID)
	})

	ep, err := d.Up(ctx, deploy.Topology{RunID: runID, Shape: shape, Target: target, ServerCPUs: "0"})
	if err != nil {
		t.Fatal(err)
	}
	node := ep.Nodes[0]
	cmd := []string{"distcache-lab", "load", "vector", "--addr", node.Addr,
		"--dataset", "synthetic", "--n", strconv.Itoa(syntheticN), "--dims", "32",
		"--clients", "1,4", "--duration", "2s"}
	if len(ep.Nodes) > 1 {
		cmd = append(cmd, "--replicas", ep.Nodes[1].Addr)
	}

	var out bytes.Buffer
	_, err = d.RunLoad(ctx, deploy.LoadSpec{
		RunID:    runID,
		Network:  ep.Network,
		LoadCPUs: "1",
		Cmd:      cmd,
	}, &out)
	if err != nil {
		t.Fatalf("load: %v\noutput:\n%s", err, out.String())
	}

	var (
		ingest, recall, catchUp *loadproto.Message
		searches                []loadproto.Message
		samples                 int
	)
	err = loadproto.Decode(bytes.NewReader(out.Bytes()), func(m loadproto.Message) error {
		switch {
		case m.Type == loadproto.TypeError:
			t.Errorf("error message: %s", m.Err)
		case m.Type == loadproto.TypeSample:
			samples++
			if m.Errors != 0 {
				t.Errorf("sample %+v has errors", m)
			}
		case m.Type == loadproto.TypeResult && m.Phase == loadproto.PhaseIngest:
			ingest = &m
		case m.Type == loadproto.TypeResult && m.Phase == loadproto.PhaseCatchUp:
			catchUp = &m
		case m.Type == loadproto.TypeResult && m.Phase == loadproto.PhaseRecall:
			recall = &m
		case m.Type == loadproto.TypeResult && m.Phase == loadproto.PhaseSearch:
			searches = append(searches, m)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("decoding the load output: %v\n%s", err, out.String())
	}

	if ingest == nil {
		t.Error("no ingest result")
	} else if ingest.Total != syntheticN || ingest.IngestSeconds <= 0 {
		t.Errorf("ingest result = %+v, want total %d and a positive time", *ingest, syntheticN)
	}
	switch {
	case len(ep.Nodes) == 1 && catchUp != nil:
		t.Errorf("catch-up result %+v without replicas", *catchUp)
	case len(ep.Nodes) > 1 && catchUp == nil:
		t.Error("no catch-up result with a replica")
	case len(ep.Nodes) > 1 && (catchUp.CatchUpMs <= 0 || catchUp.CatchUpMs >= 60000):
		t.Errorf("catch-up %g ms, want above 0 and under the 60s timeout", catchUp.CatchUpMs)
	}
	if recall == nil {
		t.Error("no recall result")
	} else if recall.Recall < 0.9 || recall.Recall > 1 {
		t.Errorf("recall = %g, want in [0.9, 1]", recall.Recall)
	}
	if len(searches) != 2 {
		t.Errorf("%d search results, want 2: %+v", len(searches), searches)
	}
	for i, s := range searches {
		if want := []int{1, 4}[min(i, 1)]; s.Clients != want {
			t.Errorf("search result %d has %d clients, want %d", i, s.Clients, want)
		}
		if s.QPS <= 0 || s.Errors != 0 {
			t.Errorf("search result %+v, want QPS > 0 and no errors", s)
		}
	}
	if samples == 0 {
		t.Error("no search samples")
	}

	card, err := d.Exec(ctx, node, []string{"redis-cli", "-p", deploy.ServerPort, "VCARD", "lab-vectors"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(card); got != strconv.Itoa(syntheticN) {
		t.Errorf("VCARD lab-vectors = %q, want %d", got, syntheticN)
	}

	if err := d.Down(ctx, runID); err != nil {
		t.Fatal(err)
	}
	cs, err := c.List(ctx, map[string]string{"label": docker.LabelRun + "=" + runID})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 0 {
		t.Errorf("containers of run %s remain: %+v", runID, cs)
	}
}

func TestRun_AgainstRedis(t *testing.T) {
	runAgainst(t, deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis}, deploy.ShapeSingle)
}

func TestRun_AgainstDistCache(t *testing.T) {
	runAgainst(t, deploy.TargetSpec{Label: "DistCache", Kind: deploy.KindDistCache}, deploy.ShapeSingle)
}

func TestRun_CatchUpRedis(t *testing.T) {
	runAgainst(t, deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis}, deploy.ShapePrimaryReplica)
}

func TestRun_CatchUpDistCache(t *testing.T) {
	runAgainst(t, deploy.TargetSpec{Label: "DistCache", Kind: deploy.KindDistCache}, deploy.ShapePrimaryReplica)
}
