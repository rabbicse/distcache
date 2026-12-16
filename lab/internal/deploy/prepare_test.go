// Tests of dataset preparation. The conversion tests need a real engine
// (LAB_DOCKER=1) and network access for pip; they write a tiny HDF5 file
// into the datasets volume with h5py and prepare it from a file:// URL. The
// synthetic test runs against a fake engine.

package deploy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/labtest"
)

// testTimeout bounds removals done after a test's context may have ended.
const testTimeout = time.Minute

// randomHex returns 8 random hex digits for throwaway container names.
func randomHex() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// tinyName is the dataset directory the conversion tests use.
const tinyName = "tiny-test"

// tinyHDF5 writes /data/tiny-test/tiny.hdf5: 200x8 train and 20x8 test
// vectors from a fixed seed, and the 20x10 cosine neighbours computed here
// with numpy, normalising to float32 and taking dot products in float64 as
// the lab's truth does.
const tinyHDF5 = `
import os
import h5py
import numpy as np

rng = np.random.default_rng(20261216)
train = rng.standard_normal((200, 8)).astype(np.float32)
test = rng.standard_normal((20, 8)).astype(np.float32)

def unit(v):
    v64 = v.astype(np.float64)
    return (v64 / np.linalg.norm(v64, axis=1, keepdims=True)).astype(np.float32).astype(np.float64)

sims = unit(test) @ unit(train).T
neighbors = np.argsort(-sims, axis=1, kind="stable")[:, :10].astype(np.int32)

os.makedirs("/data/tiny-test", exist_ok=True)
with h5py.File("/data/tiny-test/tiny.hdf5", "w") as f:
    f.create_dataset("train", data=train)
    f.create_dataset("test", data=test)
    f.create_dataset("neighbors", data=neighbors)
    f.attrs["distance"] = "angular"
`

// tinyDataset is the dataset the conversion tests prepare.
var tinyDataset = datasets.Dataset{
	Name:   tinyName,
	Metric: "angular",
	URL:    "file:///data/" + tinyName + "/tiny.hdf5",
	Dims:   8,
}

// pullRef makes sure image ref is present.
func pullRef(t *testing.T, c *docker.Client, ref string) {
	t.Helper()
	if _, err := c.ImageInspect(testCtx(t), ref); err == nil {
		return
	}
	if err := c.Pull(testCtx(t), ref); err != nil {
		t.Fatal(err)
	}
}

// runInDatasets runs cmd to completion in a labelled container from image
// with the datasets volume read-write at /data, and fails t on a non-zero
// exit.
func runInDatasets(t *testing.T, c *docker.Client, image string, cmd []string) {
	t.Helper()
	ctx := testCtx(t)
	id, err := c.Create(ctx, "distcache-lab-test-"+randomHex(), docker.ContainerSpec{
		Image:  image,
		Cmd:    cmd,
		Labels: docker.Labels(""),
		Mounts: []docker.Mount{{Volume: deploy.DatasetsVolume, Target: deploy.DatasetsMount}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_ = c.Remove(rctx, id)
	}()
	if err := c.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	code, err := c.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		var out bytes.Buffer
		_ = c.Logs(ctx, id, false, &out, &out)
		t.Fatalf("%q exited %d:\n%s", cmd, code, out.String())
	}
}

// setupTiny removes any earlier tiny-test directory, writes tiny.hdf5 into
// a fresh one and removes the directory when t ends.
func setupTiny(t *testing.T, c *docker.Client) {
	t.Helper()
	pullImage(t, c)
	pullRef(t, c, deploy.PythonImage)
	if err := c.CreateVolume(testCtx(t), deploy.DatasetsVolume, docker.Labels("")); err != nil {
		t.Fatal(err)
	}
	clean := []string{"rm", "-rf", deploy.DatasetsMount + "/" + tinyName}
	runInDatasets(t, c, testImage, clean)
	t.Cleanup(func() { runInDatasets(t, c, testImage, clean) })
	runInDatasets(t, c, deploy.PythonImage, []string{"sh", "-c",
		`pip install --no-cache-dir h5py==3.12.1 numpy==2.2.1 && python -c "$1"`, "sh", tinyHDF5})
}

func TestPrepare_ConvertsLocalHDF5(t *testing.T) {
	d, c := newDeployer(t)
	setupTiny(t, c)

	var lines []string
	m, err := d.Prepare(testCtx(t), tinyDataset, 0, func(s string) { lines = append(lines, s) })
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != tinyName || m.Base != 200 || m.Queries != 20 || m.Dims != 8 {
		t.Errorf("manifest = %+v, want name %s, base 200, queries 20, dims 8", m, tinyName)
	}
	if m.SourceURL != tinyDataset.URL {
		t.Errorf("SourceURL = %q, want %q", m.SourceURL, tinyDataset.URL)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(m.SourceSHA256) {
		t.Errorf("SourceSHA256 = %q, want 64 hex digits", m.SourceSHA256)
	}
	if len(m.Truth) != 1 {
		t.Fatalf("truth = %+v, want one entry", m.Truth)
	}
	tf := m.Truth[0]
	if tf.N != 200 || tf.Queries != 20 || tf.K != 100 || tf.File != datasets.TruthName(200, 100) {
		t.Errorf("truth = %+v, want n 200, queries 20, k 100, file %s", tf, datasets.TruthName(200, 100))
	}
	if tf.ShippedAgreement < 0.99 {
		t.Errorf("ShippedAgreement = %g, want >= 0.99", tf.ShippedAgreement)
	}
	if !slicesContainPrefix(lines, "convert ") {
		t.Errorf("progress lines = %q, want a convert line", lines)
	}

	// A second Prepare finds everything in place and changes nothing.
	again, err := d.Prepare(testCtx(t), tinyDataset, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.SourceSHA256 != m.SourceSHA256 || len(again.Truth) != 1 {
		t.Errorf("second Prepare = %+v, want the first manifest %+v", again, m)
	}
}

func TestPrepare_PinnedHashMismatch(t *testing.T) {
	d, c := newDeployer(t)
	setupTiny(t, c)

	ds := tinyDataset
	ds.SHA256 = strings.Repeat("0", 64)
	_, err := d.Prepare(testCtx(t), ds, 0, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("Prepare error = %v, want a sha256 mismatch", err)
	}
}

func TestPrepare_SyntheticNoContainers(t *testing.T) {
	fe := labtest.NewFakeEngine(t)
	d := deploy.NewDocker(docker.New(fe.Socket()), config.Config{
		BinDir: t.TempDir(), RedisImage: testImage, ServerCPUs: "0", LoadCPUs: "1",
	})
	ds, ok := datasets.Lookup("synthetic")
	if !ok {
		t.Fatal("synthetic is not a known dataset")
	}
	m, err := d.Prepare(context.Background(), ds, 2000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "" || m.Base != 0 || len(m.Truth) != 0 {
		t.Errorf("manifest = %+v, want empty", m)
	}
	for _, r := range fe.Requests() {
		if strings.Contains(r, "/containers/create") {
			t.Errorf("container created: %s", r)
		}
	}
}

// slicesContainPrefix reports whether any of lines starts with prefix.
func slicesContainPrefix(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}
