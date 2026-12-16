// This file prepares datasets: it downloads and converts an ann-benchmarks
// HDF5 file to fvecs/ivecs in a throwaway python:3.12-slim container and
// computes the lab's exact cosine truth in a throwaway Redis-image container,
// both writing into the labelled distcache-lab-datasets volume. Python and
// h5py stay inside the container; the lab stays stdlib-only.

package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/docker"
)

// Dataset preparation constants.
const (
	// PythonImage runs the HDF5 converter.
	PythonImage = "python:3.12-slim"
	// TruthQueries is how many queries the lab's truth covers.
	TruthQueries = 1000
	// TruthDepth is the depth of the lab's truth.
	TruthDepth = 100

	// convertDir is where the converter script is uploaded.
	convertDir = "/work"
	// convertScript is the converter's file name in convertDir.
	convertScript = "convert.py"
	// convertShell installs the converter's dependencies and runs it with
	// the positional arguments name, url and outdir, so none of them is
	// parsed by the shell.
	convertShell = `pip install --no-cache-dir h5py==3.12.1 numpy==2.2.1 && python ` + convertDir + "/" + convertScript + ` "$@"`
)

// Preparer makes a dataset ready to benchmark with.
type Preparer interface {
	// Prepare makes sure ds is converted in the datasets volume and has the
	// lab's truth over its first n base vectors (n 0 is the whole base),
	// reporting progress as human-readable lines, and returns its manifest.
	Prepare(ctx context.Context, ds datasets.Dataset, n int, progress func(string)) (datasets.Manifest, error)
}

// Docker implements Preparer.
var _ Preparer = (*Docker)(nil)

// datasetName is what a dataset name must look like: it becomes a directory
// name and a container argument.
var datasetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Prepare implements Preparer on the local engine:
//
//  1. the labelled volume distcache-lab-datasets is created if missing (the
//     lab never removes it);
//  2. if /data/<name>/manifest.json is missing, the converter runs in a
//     labelled python:3.12-slim container on the load CPUs;
//  3. a pinned ds.SHA256 must equal the manifest's source hash;
//  4. if the manifest has no truth for (n, 100), distcache-lab truth runs in
//     a labelled Redis-image container on the load CPUs;
//  5. the manifest is returned.
//
// The synthetic dataset needs none of this: it returns an empty manifest
// without touching the engine.
func (d *Docker) Prepare(ctx context.Context, ds datasets.Dataset, n int, progress func(string)) (datasets.Manifest, error) {
	if ds.Name == "synthetic" || ds.Metric == "synthetic" {
		return datasets.Manifest{}, nil
	}
	if !datasetName.MatchString(ds.Name) {
		return datasets.Manifest{}, fmt.Errorf("dataset name %q: want letters, digits, '.', '_' or '-'", ds.Name)
	}
	if ds.URL == "" {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: no source URL", ds.Name)
	}
	if n < 0 {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: n must not be negative, got %d", ds.Name, n)
	}
	if progress == nil {
		progress = func(string) {}
	}
	if err := d.ensureDatasetsVolume(ctx); err != nil {
		return datasets.Manifest{}, err
	}
	dir := DatasetsMount + "/" + ds.Name

	m, ok, err := d.readManifest(ctx, dir)
	if err != nil {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: %w", ds.Name, err)
	}
	if !ok {
		if err := d.convert(ctx, ds, dir, progress); err != nil {
			return datasets.Manifest{}, fmt.Errorf("dataset %s: %w", ds.Name, err)
		}
		if m, err = d.mustReadManifest(ctx, dir); err != nil {
			return datasets.Manifest{}, fmt.Errorf("dataset %s: after converting: %w", ds.Name, err)
		}
	}
	if ds.SHA256 != "" && !strings.EqualFold(m.SourceSHA256, ds.SHA256) {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: sha256 %s, want %s", ds.Name, m.SourceSHA256, ds.SHA256)
	}

	if n == 0 {
		n = m.Base
	}
	if n > m.Base {
		return datasets.Manifest{}, fmt.Errorf("dataset %s has %d base vectors, fewer than n=%d", ds.Name, m.Base, n)
	}
	if hasTruth(m, n) {
		return m, nil
	}
	progress(fmt.Sprintf("computing the exact cosine truth over %d vectors", n))
	if err := d.truth(ctx, ds, dir, n); err != nil {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: %w", ds.Name, err)
	}
	if m, err = d.mustReadManifest(ctx, dir); err != nil {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: after the truth: %w", ds.Name, err)
	}
	if !hasTruth(m, n) {
		return datasets.Manifest{}, fmt.Errorf("dataset %s: the manifest has no %s after the truth", ds.Name, datasets.TruthName(n, TruthDepth))
	}
	return m, nil
}

// hasTruth reports whether m lists the truth over the first n base vectors
// at the lab's depth.
func hasTruth(m datasets.Manifest, n int) bool {
	name := datasets.TruthName(n, TruthDepth)
	for _, t := range m.Truth {
		if t.File == name && t.N == n {
			return true
		}
	}
	return false
}

// ensureDatasetsVolume creates the labelled datasets volume unless it
// exists. A volume of that name without the lab label is refused.
func (d *Docker) ensureDatasetsVolume(ctx context.Context) error {
	ok, err := d.c.VolumeExists(ctx, DatasetsVolume)
	if err != nil {
		return fmt.Errorf("volume %s: %w", DatasetsVolume, err)
	}
	if ok {
		return nil
	}
	if err := d.c.CreateVolume(ctx, DatasetsVolume, docker.Labels("")); err != nil {
		return fmt.Errorf("volume %s: %w", DatasetsVolume, err)
	}
	return nil
}

// readManifest reads dir/manifest.json from the datasets volume with a
// one-shot cat; ok is false when the file does not exist.
func (d *Docker) readManifest(ctx context.Context, dir string) (m datasets.Manifest, ok bool, err error) {
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return m, false, err
	}
	var out bytes.Buffer
	path := dir + "/" + datasets.ManifestFile
	code, stderr, err := d.runToEnd(ctx, "distcache-lab-dataset-check-", docker.ContainerSpec{
		Image:  d.cfg.RedisImage,
		Cmd:    []string{"cat", path},
		Labels: docker.Labels(""),
		Mounts: []docker.Mount{{Volume: DatasetsVolume, Target: DatasetsMount, ReadOnly: true}},
	}, nil, &out)
	if err != nil {
		return m, false, fmt.Errorf("reading %s: %w", path, err)
	}
	if code != 0 {
		if strings.Contains(stderr, "No such file") {
			return m, false, nil
		}
		return m, false, fmt.Errorf("reading %s: cat exited %d: %s", path, code, strings.TrimSpace(stderr))
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		return m, false, fmt.Errorf("%s: %w", path, err)
	}
	return m, true, nil
}

// mustReadManifest is readManifest with a missing manifest as an error.
func (d *Docker) mustReadManifest(ctx context.Context, dir string) (datasets.Manifest, error) {
	m, ok, err := d.readManifest(ctx, dir)
	if err == nil && !ok {
		err = fmt.Errorf("%s/%s does not exist", dir, datasets.ManifestFile)
	}
	return m, err
}

// convert runs the converter for ds into dir in a labelled python container
// on the load CPUs, passing its progress lines on.
func (d *Docker) convert(ctx context.Context, ds datasets.Dataset, dir string, progress func(string)) error {
	if err := d.ensureImage(ctx, PythonImage); err != nil {
		return err
	}
	progress("installing h5py and numpy")
	stdout := &lineWriter{fn: func(line []byte) {
		if s, ok := progressLine(line); ok {
			progress(s)
		}
	}}
	upload := func(id string) error {
		// The engine creates the missing /work directory while unpacking.
		files := map[string][]byte{strings.TrimPrefix(convertDir, "/") + "/" + convertScript: datasets.ConvertScript}
		return d.c.PutArchive(ctx, id, "/", files)
	}
	code, stderr, err := d.runToEnd(ctx, "distcache-lab-convert-", docker.ContainerSpec{
		Image:      PythonImage,
		CpusetCpus: d.cfg.LoadCPUs,
		Cmd:        []string{"sh", "-c", convertShell, "sh", ds.Name, ds.URL, dir},
		Labels:     docker.Labels(""),
		Mounts:     []docker.Mount{{Volume: DatasetsVolume, Target: DatasetsMount}},
	}, upload, stdout)
	if err != nil {
		return fmt.Errorf("converting: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("converting: exited %d: %s", code, strings.TrimSpace(stderr))
	}
	return nil
}

// truth runs distcache-lab truth over the first n base vectors of the
// dataset in dir, in a labelled Redis-image container on the load CPUs with
// the binary volume and the datasets volume (read-write). It runs as root,
// like the converter, so it can write next to the files the converter wrote.
func (d *Docker) truth(ctx context.Context, ds datasets.Dataset, dir string, n int) error {
	cpus, err := config.ParseCPUSet(d.cfg.LoadCPUs)
	if err != nil {
		return fmt.Errorf("load CPUs: %w", err)
	}
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return err
	}
	binVol, err := d.EnsureBinVolume(ctx)
	if err != nil {
		return err
	}
	cmd := []string{
		BinMount + "/" + labBinary, "truth",
		"--dir", dir,
		"--n", strconv.Itoa(n),
		"--queries", strconv.Itoa(TruthQueries),
		"--k", strconv.Itoa(TruthDepth),
		"--workers", strconv.Itoa(len(cpus)),
	}
	if ds.Metric != "" {
		// The shipped-truth agreement is recorded for angular datasets;
		// the catalog alone does not know datasets outside it.
		cmd = append(cmd, "--metric", ds.Metric)
	}
	code, stderr, err := d.runToEnd(ctx, "distcache-lab-truth-", docker.ContainerSpec{
		Image:      d.cfg.RedisImage,
		CpusetCpus: d.cfg.LoadCPUs,
		Cmd:        cmd,
		Labels:     docker.Labels(""),
		Mounts: []docker.Mount{
			{Volume: binVol, Target: BinMount, ReadOnly: true},
			{Volume: DatasetsVolume, Target: DatasetsMount},
		},
	}, nil, nil)
	if err != nil {
		return fmt.Errorf("truth: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("truth: exited %d: %s", code, strings.TrimSpace(stderr))
	}
	return nil
}

// runToEnd creates a throwaway container from spec, named prefix plus a
// random suffix, calls before (if not nil) with its ID, starts it, copies
// its standard output to stdout (nil drops it) until it exits, and removes
// it. It returns the exit code and the last 4 KiB of standard error.
func (d *Docker) runToEnd(ctx context.Context, prefix string, spec docker.ContainerSpec, before func(id string) error, stdout io.Writer) (int, string, error) {
	name := prefix + randomSuffix()
	id, err := d.c.Create(ctx, name, spec)
	if err != nil {
		return 0, "", fmt.Errorf("container %s: %w", name, err)
	}
	defer d.removeDetached(ctx, id)
	if before != nil {
		if err := before(id); err != nil {
			return 0, "", fmt.Errorf("container %s: %w", name, err)
		}
	}
	if err := d.c.Start(ctx, id); err != nil {
		return 0, "", fmt.Errorf("starting %s: %w", name, err)
	}
	tail := &tailBuffer{max: stderrTail}
	logErr := d.c.Logs(ctx, id, true, stdout, tail)
	code, err := d.c.Wait(ctx, id)
	if err != nil {
		return 0, tail.String(), fmt.Errorf("waiting for %s: %w", name, err)
	}
	if logErr != nil {
		return code, tail.String(), fmt.Errorf("reading the output of %s: %w", name, logErr)
	}
	return code, tail.String(), nil
}

// progressLine turns one converter progress line into a human-readable
// line; ok is false for any other output (pip's, for example).
func progressLine(line []byte) (string, bool) {
	var p struct {
		Type  string `json:"type"`
		Phase string `json:"phase"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &p) != nil || p.Type != "progress" {
		return "", false
	}
	switch p.Phase {
	case "download":
		if p.Total > 0 {
			return fmt.Sprintf("download %s of %s", mib(p.Done), mib(p.Total)), true
		}
		return "download " + mib(p.Done), true
	case "convert":
		return fmt.Sprintf("convert %d of %d rows", p.Done, p.Total), true
	}
	return fmt.Sprintf("%s %d of %d", p.Phase, p.Done, p.Total), true
}

// mib formats a byte count in MiB.
func mib(b int64) string {
	return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
}

// maxPartialLine bounds the unterminated output lineWriter keeps.
const maxPartialLine = 64 << 10

// lineWriter calls fn with each complete line written to it, without the
// newline. An unterminated line longer than 64 KiB is dropped.
type lineWriter struct {
	fn  func(line []byte)
	buf []byte
}

// Write implements io.Writer.
func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.fn(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > maxPartialLine {
		w.buf = nil
	}
	if len(w.buf) == 0 {
		w.buf = nil
	}
	return len(p), nil
}
