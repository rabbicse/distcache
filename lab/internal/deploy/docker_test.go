// Tests of the Docker deployer against a real engine; each skips without
// LAB_DOCKER=1. Objects the lab would never make (unlabelled containers) are
// created and removed through raw Engine API requests that bypass package
// docker's label guard.

package deploy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
)

// testImage is the image the tests deploy.
const testImage = "redis:8.4"

// socketPath returns the Docker socket the tests use.
func socketPath() string {
	if s := os.Getenv("DISTCACHE_LAB_DOCKER_SOCKET"); s != "" {
		return s
	}
	return config.DefaultDockerSocket
}

// newDeployer returns a negotiated client and a deployer pinned to CPU 0
// (servers) and 1 (load), using freshly built binaries.
func newDeployer(t *testing.T) (*deploy.Docker, *docker.Client) {
	t.Helper()
	labtest.NeedDocker(t)
	c := docker.New(socketPath())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.Negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		BinDir:     labtest.BuildBinaries(t),
		RedisImage: testImage,
		ServerCPUs: "0",
		LoadCPUs:   "1",
	}
	return deploy.NewDocker(c, cfg), c
}

// newRunID returns a fresh run ID and removes the run's objects when t
// ends.
func newRunID(t *testing.T, d *deploy.Docker) string {
	t.Helper()
	var b [4]byte
	_, _ = rand.Read(b[:])
	id := "t" + hex.EncodeToString(b[:])
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = d.Down(ctx, id)
	})
	return id
}

// testCtx returns a context bounded for one test.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// assertRunGone fails t if any container or network of runID remains.
func assertRunGone(t *testing.T, c *docker.Client, runID string) {
	t.Helper()
	ctx := testCtx(t)
	cs, err := c.List(ctx, map[string]string{"label": docker.LabelRun + "=" + runID})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 0 {
		t.Errorf("containers of run %s remain: %+v", runID, cs)
	}
	nets, err := c.ListNetworks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nets {
		if n.Labels[docker.LabelRun] == runID {
			t.Errorf("network %s of run %s remains", n.Name, runID)
		}
	}
}

// raw sends an unversioned Engine API request straight to the socket,
// bypassing package docker, and returns the status and body.
func raw(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath())
		},
	}}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(testCtx(t), method, "http://docker"+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// rawCreate creates an unlabelled container named name and returns its ID.
func rawCreate(t *testing.T, name string, cmd []string) string {
	t.Helper()
	status, body := raw(t, http.MethodPost, "/containers/create?name="+url.QueryEscape(name),
		map[string]any{"Image": testImage, "Cmd": cmd})
	if status != http.StatusCreated {
		t.Fatalf("raw create %s: %d %s", name, status, body)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out.ID
}

// rawRemove force-removes a container by name or ID.
func rawRemove(t *testing.T, id string) {
	t.Helper()
	raw(t, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=1", nil)
}

// pullImage makes sure the test image is present.
func pullImage(t *testing.T, c *docker.Client) {
	t.Helper()
	if _, err := c.ImageInspect(testCtx(t), testImage); err == nil {
		return
	}
	if err := c.Pull(testCtx(t), testImage); err != nil {
		t.Fatal(err)
	}
}

// upDownSingle deploys one target, writes a key, checks the endpoints and
// removes the run.
func upDownSingle(t *testing.T, target deploy.TargetSpec, checkVersion func(string) bool) {
	d, c := newDeployer(t)
	id := newRunID(t, d)
	ctx := testCtx(t)
	ep, err := d.Up(ctx, deploy.Topology{RunID: id, Shape: deploy.ShapeSingle, Target: target, ServerCPUs: "0"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ep.Nodes) != 1 {
		t.Fatalf("nodes = %+v, want one", ep.Nodes)
	}
	n := ep.Nodes[0]
	if n.Role != "primary" || n.Host != "local" || n.Addr != n.Name+":6379" {
		t.Errorf("node = %+v", n)
	}
	out, err := d.Exec(ctx, n, []string{"redis-cli", "-p", "6379", "SET", "k", "v"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "OK" {
		t.Errorf("SET answered %q, want OK", out)
	}
	if ep.Version == "" || !checkVersion(ep.Version) {
		t.Errorf("Version = %q", ep.Version)
	}
	if !strings.HasPrefix(ep.ImageDigest, "redis@sha256:") {
		t.Errorf("ImageDigest = %q, want redis@sha256:...", ep.ImageDigest)
	}
	if len(ep.Commands) != 1 || !strings.HasPrefix(ep.Commands[0], "docker run -d --name distcache-lab-") {
		t.Errorf("Commands = %q", ep.Commands)
	}
	if err := d.Down(ctx, id); err != nil {
		t.Fatal(err)
	}
	assertRunGone(t, c, id)
}

func TestDocker_UpDownSingleRedis(t *testing.T) {
	upDownSingle(t, deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis},
		func(v string) bool { return true })
}

func TestDocker_UpDownSingleDistCache(t *testing.T) {
	upDownSingle(t, deploy.TargetSpec{Label: "DistCache", Kind: deploy.KindDistCache},
		func(v string) bool { return v[0] >= '0' && v[0] <= '9' && !strings.HasPrefix(v, "8.4") })
}

func TestDocker_ForeignNameConflictUntouched(t *testing.T) {
	d, c := newDeployer(t)
	pullImage(t, c)
	id := newRunID(t, d)
	name := deploy.ContainerName(id, 0, "primary")
	rawCreate(t, name, []string{"true"})
	t.Cleanup(func() { rawRemove(t, name) })

	_, err := d.Up(testCtx(t), deploy.Topology{RunID: id, Shape: deploy.ShapeSingle,
		Target: deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis}})
	if err == nil || !strings.Contains(err.Error(), "Conflict") {
		t.Fatalf("Up error = %v, want a name conflict", err)
	}
	if status, body := raw(t, http.MethodGet, "/containers/"+name+"/json", nil); status != http.StatusOK {
		t.Fatalf("foreign container gone after Up: %d %s", status, body)
	}
	assertRunGone(t, c, id)
}

func TestDocker_CleanupRemovesOnlyLabelled(t *testing.T) {
	d, c := newDeployer(t)
	pullImage(t, c)
	ctx := testCtx(t)
	id := newRunID(t, d)

	foreign := rawCreate(t, "distcache-lab-foreign-"+id, []string{"sleep", "300"})
	t.Cleanup(func() { rawRemove(t, foreign) })
	if status, body := raw(t, http.MethodPost, "/containers/"+foreign+"/start", nil); status != http.StatusNoContent {
		t.Fatalf("raw start: %d %s", status, body)
	}

	labelled, err := c.Create(ctx, "distcache-lab-"+id+"-0-primary", docker.ContainerSpec{
		Image: testImage, Cmd: []string{"sleep", "300"}, Labels: docker.Labels(id),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx, labelled); err != nil {
		t.Fatal(err)
	}

	n, err := d.Cleanup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Cleanup removed %d, want 1", n)
	}
	status, body := raw(t, http.MethodGet, "/containers/"+foreign+"/json", nil)
	if status != http.StatusOK {
		t.Fatalf("unlabelled container gone: %d %s", status, body)
	}
	var info struct{ State struct{ Running bool } }
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatal(err)
	}
	if !info.State.Running {
		t.Error("unlabelled container no longer running")
	}
	assertRunGone(t, c, id)
}

func TestDocker_PullFailureLeavesNothing(t *testing.T) {
	d, c := newDeployer(t)
	id := newRunID(t, d)
	_, err := d.Up(testCtx(t), deploy.Topology{RunID: id, Shape: deploy.ShapeSingle, Image: "redis:does-not-exist-lab",
		Target: deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis}})
	if err == nil {
		t.Fatal("Up with a missing image succeeded")
	}
	assertRunGone(t, c, id)
}

func TestDocker_RunLoadStreamsStdout(t *testing.T) {
	d, c := newDeployer(t)
	id := newRunID(t, d)
	ctx := testCtx(t)
	ep, err := d.Up(ctx, deploy.Topology{RunID: id, Shape: deploy.ShapeSingle,
		Target: deploy.TargetSpec{Label: "Redis 8.4 default", Kind: deploy.KindRedis}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	host, _, _ := strings.Cut(ep.Nodes[0].Addr, ":")
	cmdLine, err := d.RunLoad(ctx, deploy.LoadSpec{
		RunID:   id,
		Network: ep.Network,
		Cmd:     []string{"redis-benchmark", "-h", host, "-p", "6379", "-n", "1000", "-t", "ping", "--csv"},
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"PING_INLINE"`) {
		t.Errorf("load output lacks PING_INLINE:\n%s", out.String())
	}
	if !strings.HasPrefix(cmdLine, "docker run -d --name distcache-lab-"+id+"-load") {
		t.Errorf("command line = %q", cmdLine)
	}
	cs, err := c.List(ctx, map[string]string{"name": "distcache-lab-" + id + "-load"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 0 {
		t.Errorf("load container remains: %+v", cs)
	}
}

func TestDocker_BinVolumeReused(t *testing.T) {
	d, _ := newDeployer(t)
	ctx := testCtx(t)
	first, err := d.EnsureBinVolume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.EnsureBinVolume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("names differ: %s, %s", first, second)
	}
	filters := `{"name":["` + first + `"],"label":["distcache-lab=1"]}`
	status, body := raw(t, http.MethodGet, "/volumes?filters="+url.QueryEscape(filters), nil)
	if status != http.StatusOK {
		t.Fatalf("listing volumes: %d %s", status, body)
	}
	var vols struct{ Volumes []struct{ Name string } }
	if err := json.Unmarshal(body, &vols); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, v := range vols.Volumes {
		if v.Name == first {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d volumes named %s, want 1", count, first)
	}
}

func TestInfoField(t *testing.T) {
	info := "# Replication\r\nrole:master\r\nmaster_repl_offset:42\r\n"
	if got := deploy.InfoField(info, "master_repl_offset"); got != "42" {
		t.Errorf("master_repl_offset = %q, want 42", got)
	}
	if got := deploy.InfoField(info, "role"); got != "master" {
		t.Errorf("role = %q, want master", got)
	}
	if got := deploy.InfoField(info, "slave_repl_offset"); got != "" {
		t.Errorf("missing field = %q, want empty", got)
	}
}

func TestDocker_PrimaryReplica(t *testing.T) {
	for _, target := range []deploy.TargetSpec{
		{Label: "Redis 8.4 default", Kind: deploy.KindRedis},
		{Label: "DistCache", Kind: deploy.KindDistCache},
	} {
		t.Run(string(target.Kind), func(t *testing.T) {
			d, _ := newDeployer(t)
			id := newRunID(t, d)
			ctx := testCtx(t)
			ep, err := d.Up(ctx, deploy.Topology{RunID: id, Shape: deploy.ShapePrimaryReplica, Target: target, ServerCPUs: "0"})
			if err != nil {
				t.Fatal(err)
			}
			if len(ep.Nodes) != 2 || ep.Nodes[0].Role != "primary" || ep.Nodes[1].Role != "replica" {
				t.Fatalf("nodes = %+v, want primary then replica", ep.Nodes)
			}
			for _, n := range ep.Nodes {
				if n.CPUs != "0" {
					t.Errorf("%s CPUs = %q, want 0", n.Name, n.CPUs)
				}
			}
			if len(ep.Commands) != 2 {
				t.Fatalf("Commands = %q, want two", ep.Commands)
			}
			if !strings.Contains(ep.Commands[1], "--replicaof "+ep.Nodes[0].Name+" 6379") {
				t.Errorf("replica command lacks --replicaof: %s", ep.Commands[1])
			}

			primary, replica := ep.Nodes[0], ep.Nodes[1]
			if _, err := d.Exec(ctx, primary, []string{"sh", "-c",
				`for i in $(seq 1 1000); do echo "SET k$i v"; done | redis-cli -p 6379`}); err != nil {
				t.Fatal(err)
			}
			took, err := deploy.CatchUp(ctx, d, ep, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if took >= 5*time.Second {
				t.Errorf("CatchUp took %s, want < 5s", took)
			}
			out, err := d.Exec(ctx, replica, []string{"redis-cli", "-p", "6379", "DBSIZE"})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(out); got != "1000" {
				t.Errorf("replica DBSIZE = %q, want 1000", got)
			}

			stats, err := d.Stats(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(stats) != 2 {
				t.Fatalf("Stats = %+v, want two entries", stats)
			}
			for _, s := range stats {
				if s.UsedMemory == 0 || s.ContainerMemBytes == 0 {
					t.Errorf("stats of %s = %+v, want non-zero memory", s.Node, s)
				}
			}
		})
	}
}

func TestCatchUp_SingleNode(t *testing.T) {
	ep := deploy.Endpoints{Nodes: []deploy.Node{{Role: "primary", Name: "p"}}}
	took, err := deploy.CatchUp(context.Background(), nil, ep, time.Second)
	if err != nil || took != 0 {
		t.Errorf("CatchUp of a single node = %s, %v; want 0, nil", took, err)
	}
}
