// Tests for the Docker client against labtest.FakeEngine: version
// negotiation, the label guard on every destructive call, list filters,
// stream demultiplexing, exec, pull errors and memory stats. No real Docker
// engine is needed.
package docker_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
)

// writeJSON answers v as JSON.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// frame returns one multiplexed-stream frame.
func frame(stream byte, payload string) []byte {
	n := len(payload)
	return append([]byte{stream, 0, 0, 0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, payload...)
}

// newClient returns a fake engine and a client negotiated at 1.47.
func newClient(t *testing.T) (*labtest.FakeEngine, *docker.Client) {
	t.Helper()
	fe := labtest.NewFakeEngine(t)
	fe.Handle("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"ApiVersion": "1.47", "MinAPIVersion": "1.24"})
	})
	c := docker.New(fe.Socket())
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return fe, c
}

// hasMethod reports whether any recorded request used method.
func hasMethod(reqs []string, method string) bool {
	return slices.ContainsFunc(reqs, func(r string) bool { return strings.HasPrefix(r, method+" ") })
}

func TestNegotiate(t *testing.T) {
	cases := []struct {
		answer  string
		want    string
		wantErr string
	}{
		{`{"ApiVersion":"1.51","MinAPIVersion":"1.44"}`, "1.47", ""},
		{`{"ApiVersion":"1.45","MinAPIVersion":"1.24"}`, "1.45", ""},
		{`{"ApiVersion":"1.52","MinAPIVersion":"1.50"}`, "1.50", ""},
		{`{"ApiVersion":"1.40"}`, "", "docker API 1.40 is older than 1.41"},
	}
	for _, tc := range cases {
		t.Run(tc.answer, func(t *testing.T) {
			fe := labtest.NewFakeEngine(t)
			fe.Handle("GET /version", func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, tc.answer)
			})
			c := docker.New(fe.Socket())
			got, err := c.Negotiate(context.Background())
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Negotiate = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestInfo(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"NCPU": 8, "MemTotal": 1 << 30, "ServerVersion": "27.0.1"})
	})
	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.NCPU != 8 || info.MemTotal != 1<<30 || info.ServerVersion != "27.0.1" {
		t.Fatalf("Info = %+v", info)
	}
	if c.Version() != "1.47" {
		t.Fatalf("Version = %q", c.Version())
	}
}

func TestClient_SocketMissing(t *testing.T) {
	c := docker.New("/nonexistent.sock")
	_, err := c.Negotiate(context.Background())
	if err == nil || !strings.Contains(err.Error(), "/nonexistent.sock") {
		t.Fatalf("err = %v, want one naming /nonexistent.sock", err)
	}
}

func TestAPIError(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("POST /containers/create", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"message":"Conflict. The container name \"/x\" is already in use"}`)
	})
	_, err := c.Create(context.Background(), "x", docker.ContainerSpec{Image: "redis:8.4"})
	var ae *docker.APIError
	if !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Message, "already in use") {
		t.Fatalf("err = %v, want APIError 409", err)
	}
	if !docker.IsConflict(err) {
		t.Fatal("IsConflict = false")
	}
}

func TestLabels(t *testing.T) {
	if l := docker.Labels(""); len(l) != 1 || l[docker.LabelKey] != "1" {
		t.Fatalf("Labels(\"\") = %v", l)
	}
	if l := docker.Labels("r1"); len(l) != 2 || l[docker.LabelRun] != "r1" {
		t.Fatalf("Labels(r1) = %v", l)
	}
}

func TestCreate_AddsLabel(t *testing.T) {
	fe, c := newClient(t)
	var body struct {
		Image      string
		Labels     map[string]string
		HostConfig struct {
			CpusetCpus  string
			NetworkMode string
			Mounts      []struct {
				Type, Source, Target string
				ReadOnly             bool
			}
		}
	}
	var name string
	fe.Handle("GET /volumes/v", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Name": "v", "Labels": docker.Labels("")})
	})
	fe.Handle("POST /containers/create", func(w http.ResponseWriter, r *http.Request) {
		name = r.URL.Query().Get("name")
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]string{"Id": "c1"})
	})
	id, err := c.Create(context.Background(), "x", docker.ContainerSpec{
		Image: "redis:8.4", CpusetCpus: "0", Network: "n",
		Mounts: []docker.Mount{{Volume: "v", Target: "/opt/distcache", ReadOnly: true}},
	})
	if err != nil || id != "c1" {
		t.Fatalf("Create = %q, %v", id, err)
	}
	if name != "x" {
		t.Fatalf("name = %q", name)
	}
	if body.Labels["distcache-lab"] != "1" {
		t.Fatalf("Labels = %v", body.Labels)
	}
	if body.HostConfig.CpusetCpus != "0" || body.HostConfig.NetworkMode != "n" {
		t.Fatalf("HostConfig = %+v", body.HostConfig)
	}
	m := body.HostConfig.Mounts
	if len(m) != 1 || m[0].Type != "volume" || m[0].Source != "v" || m[0].Target != "/opt/distcache" || !m[0].ReadOnly {
		t.Fatalf("Mounts = %+v", m)
	}
}

func TestCreate_RefusesLabelsWithoutLabKey(t *testing.T) {
	fe, c := newClient(t)
	ctx := context.Background()
	_, err := c.Create(ctx, "x", docker.ContainerSpec{Image: "redis:8.4", Labels: map[string]string{"other": "1"}})
	if !errors.Is(err, docker.ErrNotLabelled) {
		t.Fatalf("Create err = %v, want ErrNotLabelled", err)
	}
	if _, err := c.CreateNetwork(ctx, "n", map[string]string{"distcache-lab": "0"}); !errors.Is(err, docker.ErrNotLabelled) {
		t.Fatalf("CreateNetwork err = %v, want ErrNotLabelled", err)
	}
	if err := c.CreateVolume(ctx, "v", map[string]string{"x": "y"}); !errors.Is(err, docker.ErrNotLabelled) {
		t.Fatalf("CreateVolume err = %v, want ErrNotLabelled", err)
	}
	for _, r := range fe.Requests() {
		if strings.HasPrefix(r, "POST ") {
			t.Fatalf("request sent for a refused create: %s", r)
		}
	}
}

// unlabelledEngine returns a fake engine whose container c1 and network n1
// exist without the lab label, answering every other call with success.
func unlabelledEngine(t *testing.T) (*labtest.FakeEngine, *docker.Client) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/c1/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Id": "c1", "Config": map[string]any{"Labels": map[string]string{}}})
	})
	fe.Handle("GET /networks/n1", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Id": "n1", "Labels": map[string]string{"com.example": "x"}})
	})
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	fe.Handle("DELETE /containers/c1", ok)
	fe.Handle("POST /containers/c1/stop", ok)
	fe.Handle("POST /containers/c1/start", ok)
	fe.Handle("POST /containers/c1/exec", ok)
	fe.Handle("PUT /containers/c1/archive", ok)
	fe.Handle("DELETE /networks/n1", ok)
	return fe, c
}

func TestRemove_RefusesUnlabelled(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*docker.Client) error{
		"Remove":        func(c *docker.Client) error { return c.Remove(ctx, "c1") },
		"Stop":          func(c *docker.Client) error { return c.Stop(ctx, "c1", time.Second) },
		"RemoveNetwork": func(c *docker.Client) error { return c.RemoveNetwork(ctx, "n1") },
		"Start":         func(c *docker.Client) error { return c.Start(ctx, "c1") },
		"Exec": func(c *docker.Client) error {
			_, _, _, err := c.Exec(ctx, "c1", []string{"true"})
			return err
		},
		"PutArchive": func(c *docker.Client) error {
			return c.PutArchive(ctx, "c1", "/tmp", map[string][]byte{"f": []byte("x")})
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			fe, c := unlabelledEngine(t)
			if err := call(c); !errors.Is(err, docker.ErrNotLabelled) {
				t.Fatalf("err = %v, want ErrNotLabelled", err)
			}
			reqs := fe.Requests()
			for _, m := range []string{"DELETE", "POST", "PUT"} {
				if hasMethod(reqs, m) {
					t.Fatalf("%s request made on an unlabelled object: %v", m, reqs)
				}
			}
		})
	}
}

func TestRemove_LabelledGoesThrough(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/c2/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Id": "c2", "Config": map[string]any{"Labels": docker.Labels("r1")}})
	})
	var query url.Values
	fe.Handle("DELETE /containers/c2", func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Remove(context.Background(), "c2"); err != nil {
		t.Fatal(err)
	}
	if query.Get("force") != "1" || query.Get("v") != "0" {
		t.Fatalf("remove query = %v, want force=1 v=0", query)
	}
}

func TestCreateVolume_RefusesExistingUnlabelled(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("POST /volumes/create", func(w http.ResponseWriter, _ *http.Request) {
		// The engine returns an existing volume of the same name as is.
		writeJSON(w, map[string]any{"Name": "v", "Labels": nil})
	})
	fe.Handle("GET /volumes/v", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Name": "v", "Labels": map[string]string{}})
	})
	ctx := context.Background()
	if err := c.CreateVolume(ctx, "v", nil); !errors.Is(err, docker.ErrNotLabelled) {
		t.Fatalf("CreateVolume err = %v, want ErrNotLabelled", err)
	}
	exists, err := c.VolumeExists(ctx, "v")
	if !exists || !errors.Is(err, docker.ErrNotLabelled) {
		t.Fatalf("VolumeExists = %v, %v; want true, ErrNotLabelled", exists, err)
	}
	exists, err = c.VolumeExists(ctx, "missing")
	if exists || err != nil {
		t.Fatalf("VolumeExists(missing) = %v, %v", exists, err)
	}
}

func TestList_AlwaysFiltersLabel(t *testing.T) {
	fe, c := newClient(t)
	var filters map[string][]string
	var all string
	fe.Handle("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		all = r.URL.Query().Get("all")
		if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
			t.Error(err)
		}
		writeJSON(w, []map[string]any{{"Id": "c1", "Names": []string{"/x"}, "Labels": docker.Labels("r1")}})
	})
	objs, err := c.List(context.Background(), map[string]string{"label": "distcache-lab.run=r1"})
	if err != nil {
		t.Fatal(err)
	}
	if all != "1" {
		t.Fatalf("all = %q", all)
	}
	got := filters["label"]
	if !slices.Contains(got, "distcache-lab=1") || !slices.Contains(got, "distcache-lab.run=r1") {
		t.Fatalf("label filters = %v", got)
	}
	if len(objs) != 1 || objs[0].ID != "c1" || objs[0].Name != "x" {
		t.Fatalf("List = %+v", objs)
	}
}

func TestListNetworks_FiltersLabel(t *testing.T) {
	fe, c := newClient(t)
	var filters map[string][]string
	fe.Handle("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
		writeJSON(w, []map[string]any{{"Id": "n1", "Name": "lab-net", "Labels": docker.Labels("")}})
	})
	objs, err := c.ListNetworks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(filters["label"], []string{"distcache-lab=1"}) {
		t.Fatalf("filters = %v", filters)
	}
	if len(objs) != 1 || objs[0].Name != "lab-net" {
		t.Fatalf("ListNetworks = %+v", objs)
	}
}

func TestLogs_Demux(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/c1/logs", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(frame(1, "abc"))
		w.Write(frame(2, "xy"))
	})
	var out, errOut strings.Builder
	if err := c.Logs(context.Background(), "c1", false, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if out.String() != "abc" || errOut.String() != "xy" {
		t.Fatalf("stdout %q stderr %q", out.String(), errOut.String())
	}
}

func TestExec_ReturnsExitCode(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/c1/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Id": "c1", "Config": map[string]any{"Labels": docker.Labels("")}})
	})
	var cmd []string
	fe.Handle("POST /containers/c1/exec", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Cmd []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		cmd = in.Cmd
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]string{"Id": "e1"})
	})
	fe.Handle("POST /exec/e1/start", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(frame(1, "out"))
		w.Write(frame(2, "err"))
	})
	fe.Handle("GET /exec/e1/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"ExitCode": 1, "Running": false})
	})
	stdout, stderr, exit, err := c.Exec(context.Background(), "c1", []string{"redis-cli", "ping"})
	if err != nil {
		t.Fatal(err)
	}
	if exit != 1 || stdout != "out" || stderr != "err" {
		t.Fatalf("Exec = %q, %q, %d", stdout, stderr, exit)
	}
	if !slices.Equal(cmd, []string{"redis-cli", "ping"}) {
		t.Fatalf("Cmd = %v", cmd)
	}
}

func TestPull_StreamError(t *testing.T) {
	fe, c := newClient(t)
	var query url.Values
	fe.Handle("POST /images/create", func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		io.WriteString(w, `{"status":"Pulling from library/redis"}`+"\n")
		io.WriteString(w, `{"error":"manifest unknown","errorDetail":{"message":"manifest unknown"}}`+"\n")
	})
	err := c.Pull(context.Background(), "redis:9.9")
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatalf("err = %v, want manifest unknown", err)
	}
	if query.Get("fromImage") != "redis" || query.Get("tag") != "9.9" {
		t.Fatalf("query = %v", query)
	}
}

func TestPull_Success(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("POST /images/create", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"status":"Pulling"}`+"\n"+`{"status":"Status: Image is up to date"}`+"\n")
	})
	if err := c.Pull(context.Background(), "localhost:5000/lab/redis:8.4"); err != nil {
		t.Fatal(err)
	}
}

func TestMemUsage_SubtractsInactiveFile(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/c1/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("stream") != "false" {
			t.Errorf("stream = %q", r.URL.Query().Get("stream"))
		}
		io.WriteString(w, `{"memory_stats":{"usage":1000,"stats":{"inactive_file":200}}}`)
	})
	got, err := c.MemUsage(context.Background(), "c1")
	if err != nil || got != 800 {
		t.Fatalf("MemUsage = %d, %v; want 800", got, err)
	}
}

func TestCreate_RefusesBadMounts(t *testing.T) {
	cases := map[string]struct {
		handler http.HandlerFunc
		want    func(error) bool
	}{
		"unlabelled": {
			func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"Name": "v", "Labels": map[string]string{"other": "1"}})
			},
			func(err error) bool { return errors.Is(err, docker.ErrNotLabelled) },
		},
		"missing": {
			func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				writeJSON(w, map[string]string{"message": "no such volume"})
			},
			func(err error) bool { return err != nil },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fe, c := newClient(t)
			fe.Handle("GET /volumes/v", tc.handler)
			fe.Handle("POST /containers/create", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				writeJSON(w, map[string]string{"Id": "c1"})
			})
			_, err := c.Create(context.Background(), "x", docker.ContainerSpec{
				Image: "redis:8.4", Mounts: []docker.Mount{{Volume: "v", Target: "/opt"}},
			})
			if !tc.want(err) {
				t.Fatalf("Create err = %v", err)
			}
			for _, r := range fe.Requests() {
				if strings.HasPrefix(r, "POST /containers/create") {
					t.Fatalf("container created despite a bad mount: %v", fe.Requests())
				}
			}
		})
	}
}

func TestCreateNetwork_SendsCheckDuplicate(t *testing.T) {
	fe, c := newClient(t)
	var body struct {
		Name           string
		CheckDuplicate bool
		Labels         map[string]string
	}
	fe.Handle("POST /networks/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]string{"Id": "n1"})
	})
	id, err := c.CreateNetwork(context.Background(), "lab-net", nil)
	if err != nil || id != "n1" {
		t.Fatalf("CreateNetwork = %q, %v", id, err)
	}
	if !body.CheckDuplicate || body.Name != "lab-net" || body.Labels["distcache-lab"] != "1" {
		t.Fatalf("body = %+v, want CheckDuplicate true", body)
	}
}

func TestStop_ActsOnInspectedID(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /containers/web/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"Id": "abc123", "Config": map[string]any{"Labels": docker.Labels("")}})
	})
	fe.Handle("POST /containers/abc123/stop", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.Stop(context.Background(), "web", time.Second); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fe.Requests(), "POST /containers/abc123/stop?t=1") {
		t.Fatalf("requests = %v, want the stop to name the inspected Id", fe.Requests())
	}
}

func TestImageInspect_EscapesReference(t *testing.T) {
	fe, c := newClient(t)
	fe.Handle("GET /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Id": "sha256:1", "RepoDigests": []string{"x@sha256:2"}})
	})
	img, err := c.ImageInspect(context.Background(), "ghcr.io/org/redis:8.4")
	if err != nil || img.ID != "sha256:1" {
		t.Fatalf("ImageInspect = %+v, %v", img, err)
	}
	if !slices.Contains(fe.Requests(), "GET /images/ghcr.io/org/redis:8.4/json") {
		t.Fatalf("requests = %v", fe.Requests())
	}
	for _, bad := range []string{"../etc", "a/../b", "", "a//b"} {
		if _, err := c.ImageInspect(context.Background(), bad); err == nil {
			t.Errorf("ImageInspect(%q): no error", bad)
		}
	}
	if _, err := c.ImageInspect(context.Background(), "a b?c#d"); err != nil {
		t.Fatalf("escaped ref: %v", err)
	}
	if !slices.Contains(fe.Requests(), "GET /images/a b?c#d/json") {
		t.Fatalf("requests = %v, want the decoded path to hold the reference", fe.Requests())
	}
}
