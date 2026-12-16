// Tests of the binary volume against labtest.FakeEngine: a volume is used
// only once its .complete marker holds the binaries' hash, so an upload cut
// short is redone. No Docker is needed.

package deploy_test

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
)

// volumeEngine is a fake engine holding one binary volume: whether it
// exists and the files in it. failPuts makes that many archive uploads
// fail first.
type volumeEngine struct {
	fe *labtest.FakeEngine

	mu       sync.Mutex
	exists   bool
	files    map[string]string
	uploads  [][]string // file names of each upload, in order
	creates  int        // volume creates
	failPuts int
}

// newVolumeEngine starts the fake engine and returns it with a deployer
// on it whose bin directory holds two small binaries.
func newVolumeEngine(t *testing.T) (*volumeEngine, *deploy.Docker, string) {
	t.Helper()
	v := &volumeEngine{fe: labtest.NewFakeEngine(t), files: map[string]string{}}
	js := func(w http.ResponseWriter, x any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(x)
	}
	lab := map[string]string{docker.LabelKey: "1"}
	v.fe.Handle("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		js(w, map[string]string{"ApiVersion": "1.47", "MinAPIVersion": "1.24"})
	})
	v.fe.Handle("GET /images/", func(w http.ResponseWriter, _ *http.Request) {
		js(w, map[string]any{"Id": "sha256:img"})
	})
	v.fe.Handle("GET /volumes/{name}", func(w http.ResponseWriter, _ *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if !v.exists {
			http.Error(w, `{"message":"no such volume"}`, http.StatusNotFound)
			return
		}
		js(w, map[string]any{"Labels": lab})
	})
	v.fe.Handle("POST /volumes/create", func(w http.ResponseWriter, _ *http.Request) {
		v.mu.Lock()
		v.exists = true
		v.creates++
		v.mu.Unlock()
		js(w, map[string]any{"Labels": lab})
	})
	v.fe.Handle("POST /containers/create", func(w http.ResponseWriter, _ *http.Request) {
		js(w, map[string]string{"Id": "helper1"})
	})
	v.fe.Handle("GET /containers/helper1/json", func(w http.ResponseWriter, _ *http.Request) {
		js(w, map[string]any{"Id": "helper1", "Config": map[string]any{"Labels": lab}})
	})
	v.fe.Handle("DELETE /containers/helper1", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	v.fe.Handle("PUT /containers/helper1/archive", func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.failPuts > 0 {
			v.failPuts--
			http.Error(w, `{"message":"disk full"}`, http.StatusInternalServerError)
			return
		}
		tr := tar.NewReader(r.Body)
		var names []string
		for {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(tr)
			v.files[hdr.Name] = string(b)
			names = append(names, hdr.Name)
		}
		v.uploads = append(v.uploads, names)
		w.WriteHeader(http.StatusOK)
	})
	v.fe.Handle("GET /containers/helper1/archive", func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		name := filepath.Base(r.URL.Query().Get("path"))
		data, ok := v.files[name]
		if !ok {
			http.Error(w, `{"message":"no such file"}`, http.StatusNotFound)
			return
		}
		tw := tar.NewWriter(w)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, data)
		_ = tw.Close()
	})

	c := docker.New(v.fe.Socket())
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"distcache-server": "server", "distcache-lab": "lab"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte("serverlab"))
	d := deploy.NewDocker(c, config.Config{BinDir: dir, RedisImage: "redis:8.4"})
	return v, d, hex.EncodeToString(sum[:])
}

// state returns what the volume holds and the uploads so far.
func (v *volumeEngine) state() (exists bool, files map[string]string, uploads [][]string, creates int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.exists, maps.Clone(v.files), slices.Clone(v.uploads), v.creates
}

func TestBinVolume_FreshWritesMarkerLast(t *testing.T) {
	v, d, sum := newVolumeEngine(t)
	name, err := d.EnsureBinVolume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if name != "distcache-lab-bin-"+sum[:12] {
		t.Errorf("name %q", name)
	}
	_, files, uploads, creates := v.state()
	if creates != 1 {
		t.Errorf("%d volume creates, want 1", creates)
	}
	if len(uploads) != 2 || !slices.Equal(uploads[1], []string{".complete"}) || slices.Contains(uploads[0], ".complete") {
		t.Errorf("uploads %q, want the binaries, then .complete alone", uploads)
	}
	if strings.TrimSpace(files[".complete"]) != sum || files["distcache-server"] != "server" || files["distcache-lab"] != "lab" {
		t.Errorf("volume files %q", files)
	}
}

func TestBinVolume_HalfFilledIsRefilled(t *testing.T) {
	v, d, sum := newVolumeEngine(t)
	// The first upload fails after the volume was created: no marker.
	v.failPuts = 1
	if _, err := d.EnsureBinVolume(context.Background()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("first EnsureBinVolume: %v, want the upload error", err)
	}
	exists, files, _, _ := v.state()
	if !exists || files[".complete"] != "" {
		t.Fatalf("after the failure: exists %v, files %q", exists, files)
	}
	// The next call finds the volume without a marker and fills it.
	if _, err := d.EnsureBinVolume(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, files, uploads, creates := v.state()
	if creates != 1 {
		t.Errorf("%d volume creates, want the existing volume reused", creates)
	}
	if strings.TrimSpace(files[".complete"]) != sum || files["distcache-server"] != "server" {
		t.Errorf("volume files %q after the refill", files)
	}
	if len(uploads) != 2 {
		t.Errorf("uploads %q, want binaries and marker", uploads)
	}
}

func TestBinVolume_CompleteIsReused(t *testing.T) {
	v, d, sum := newVolumeEngine(t)
	v.exists = true
	v.files = map[string]string{"distcache-server": "server", "distcache-lab": "lab", ".complete": sum + "\n"}
	for range 2 {
		if _, err := d.EnsureBinVolume(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, uploads, creates := v.state(); len(uploads) != 0 || creates != 0 {
		t.Errorf("uploads %q, creates %d; want neither for a complete volume", uploads, creates)
	}
	// The marker is read once per process.
	reads := 0
	for _, r := range v.fe.Requests() {
		if strings.HasPrefix(r, "GET /containers/helper1/archive") {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("marker read %d times, want 1", reads)
	}
}

func TestBinVolume_WrongMarkerIsRefilled(t *testing.T) {
	v, d, sum := newVolumeEngine(t)
	v.exists = true
	v.files = map[string]string{".complete": "0000\n"}
	if _, err := d.EnsureBinVolume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, files, _, _ := v.state(); strings.TrimSpace(files[".complete"]) != sum || files["distcache-lab"] != "lab" {
		t.Errorf("volume files %q", files)
	}
}
