// This file manages the distcache-lab-bin volume: the Linux distcache-server
// and distcache-lab binaries, mounted read-only at /opt/distcache in every
// target and load container so they run from the stock Redis image.

package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/rabbicse/distcache/lab/internal/docker"
)

// BinMount is where the binary volume is mounted.
const BinMount = "/opt/distcache"

// Binary names in the bin directory and the volume.
const (
	serverBinary = "distcache-server"
	labBinary    = "distcache-lab"
)

// EnsureBinVolume returns the name of the volume holding the current
// binaries from the configured bin directory, creating and filling it when
// it does not exist yet. The name carries the first 12 hex digits of
// sha256(distcache-server || distcache-lab), so new binaries get a new
// volume and unchanged ones reuse the old one.
func (d *Docker) EnsureBinVolume(ctx context.Context) (string, error) {
	server, err := readBinary(d.cfg.BinDir, serverBinary)
	if err != nil {
		return "", err
	}
	lab, err := readBinary(d.cfg.BinDir, labBinary)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(server)
	h.Write(lab)
	name := "distcache-lab-bin-" + hex.EncodeToString(h.Sum(nil))[:12]

	d.binMu.Lock()
	defer d.binMu.Unlock()
	exists, err := d.c.VolumeExists(ctx, name)
	if err != nil {
		return "", fmt.Errorf("binary volume %s: %w", name, err)
	}
	if exists {
		return name, nil
	}
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return "", err
	}
	if err := d.c.CreateVolume(ctx, name, docker.Labels("")); err != nil {
		return "", fmt.Errorf("binary volume %s: %w", name, err)
	}
	// A created, never started helper container gives the volume a place
	// to receive the archive.
	helper := "distcache-lab-binvol-" + randomSuffix()
	id, err := d.c.Create(ctx, helper, docker.ContainerSpec{
		Image:  d.cfg.RedisImage,
		Cmd:    []string{"true"},
		Labels: docker.Labels(""),
		Mounts: []docker.Mount{{Volume: name, Target: BinMount}},
	})
	if err != nil {
		return "", fmt.Errorf("binary volume %s: helper container: %w", name, err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = d.c.Remove(rctx, id)
	}()
	files := map[string][]byte{serverBinary: server, labBinary: lab}
	if err := d.c.PutArchive(ctx, id, BinMount, files); err != nil {
		return "", fmt.Errorf("binary volume %s: uploading binaries: %w", name, err)
	}
	return name, nil
}

// readBinary reads dir/name; a missing file gives an error naming it and
// how to build it.
func readBinary(dir, name string) ([]byte, error) {
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s not found: build the Linux binaries with make lab-bins and point --bin-dir at bin/lab-linux", path)
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}
