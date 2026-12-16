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
	"strings"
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

// binMarker is the file written into the binary volume after the binaries.
// It holds their content hash, so a volume whose upload was cut short (an
// error or a crash between creating the volume and the end of the upload)
// is recognised and filled again instead of being reused empty.
const binMarker = ".complete"

// BinVolume is the binary volume of the current binaries: its name and the
// sha256 of distcache-server followed by distcache-lab, in hex. The name
// carries the first 12 hex digits of the hash.
type BinVolume struct {
	Name   string
	SHA256 string
}

// EnsureBinVolume returns the name of the volume holding the current
// binaries from the configured bin directory; see ensureBinVolume.
func (d *Docker) EnsureBinVolume(ctx context.Context) (string, error) {
	v, err := d.ensureBinVolume(ctx)
	return v.Name, err
}

// ensureBinVolume returns the volume holding the current binaries,
// creating it when it does not exist yet. New binaries get a new volume
// and unchanged ones reuse the old one. A volume is used only once its
// marker file holds the binaries' hash: one without it (or with another
// hash) gets the binaries uploaded again, then the marker, last. Once a
// volume is checked this process does not read its marker again.
func (d *Docker) ensureBinVolume(ctx context.Context) (BinVolume, error) {
	server, err := readBinary(d.cfg.BinDir, serverBinary)
	if err != nil {
		return BinVolume{}, err
	}
	lab, err := readBinary(d.cfg.BinDir, labBinary)
	if err != nil {
		return BinVolume{}, err
	}
	h := sha256.New()
	h.Write(server)
	h.Write(lab)
	sum := hex.EncodeToString(h.Sum(nil))
	v := BinVolume{Name: "distcache-lab-bin-" + sum[:12], SHA256: sum}

	d.binMu.Lock()
	defer d.binMu.Unlock()
	exists, err := d.c.VolumeExists(ctx, v.Name)
	if err != nil {
		return BinVolume{}, fmt.Errorf("binary volume %s: %w", v.Name, err)
	}
	if exists && d.binReady[v.Name] {
		return v, nil
	}
	delete(d.binReady, v.Name)
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return BinVolume{}, err
	}
	if !exists {
		if err := d.c.CreateVolume(ctx, v.Name, docker.Labels("")); err != nil {
			return BinVolume{}, fmt.Errorf("binary volume %s: %w", v.Name, err)
		}
	}
	// A created, never started helper container gives the volume a place
	// to read the marker from and to receive the archive.
	helper := "distcache-lab-binvol-" + randomSuffix()
	id, err := d.c.Create(ctx, helper, docker.ContainerSpec{
		Image:  d.cfg.RedisImage,
		Cmd:    []string{"true"},
		Labels: docker.Labels(""),
		Mounts: []docker.Mount{{Volume: v.Name, Target: BinMount}},
	})
	if err != nil {
		return BinVolume{}, fmt.Errorf("binary volume %s: helper container: %w", v.Name, err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = d.c.Remove(rctx, id)
	}()
	if exists {
		marker, err := d.c.GetFile(ctx, id, BinMount+"/"+binMarker)
		switch {
		case err == nil && strings.TrimSpace(string(marker)) == sum:
			d.binReady[v.Name] = true
			return v, nil
		case err != nil && !docker.IsNotFound(err):
			return BinVolume{}, fmt.Errorf("binary volume %s: reading %s: %w", v.Name, binMarker, err)
		}
		// No marker, or another hash: an earlier upload did not finish.
	}
	files := map[string][]byte{serverBinary: server, labBinary: lab}
	if err := d.c.PutArchive(ctx, id, BinMount, files); err != nil {
		return BinVolume{}, fmt.Errorf("binary volume %s: uploading binaries: %w", v.Name, err)
	}
	if err := d.c.PutArchive(ctx, id, BinMount, map[string][]byte{binMarker: []byte(sum + "\n")}); err != nil {
		return BinVolume{}, fmt.Errorf("binary volume %s: writing %s: %w", v.Name, binMarker, err)
	}
	d.binReady[v.Name] = true
	return v, nil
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
