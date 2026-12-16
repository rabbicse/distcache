// This file covers containers: create, start, stop, remove, wait, list,
// logs, exec, archive upload and download and memory stats. Start, Stop,
// Remove, Exec, PutArchive and GetFile inspect the container first and
// refuse one without the lab label.

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Mount attaches a named volume to a container.
type Mount struct {
	// Volume is the volume name.
	Volume string
	// Target is the path inside the container.
	Target string
	// ReadOnly mounts the volume read-only.
	ReadOnly bool
}

// ContainerSpec describes a container to create.
type ContainerSpec struct {
	Image      string
	User       string
	CpusetCpus string
	Network    string
	Cmd        []string
	Entrypoint []string
	Env        []string
	Labels     map[string]string
	Mounts     []Mount
}

// createBody is the JSON body of POST /containers/create.
type createBody struct {
	Image      string
	User       string            `json:",omitempty"`
	Cmd        []string          `json:",omitempty"`
	Entrypoint []string          `json:",omitempty"`
	Env        []string          `json:",omitempty"`
	Labels     map[string]string `json:",omitempty"`
	HostConfig createHostConfig
}

// createHostConfig is the HostConfig part of createBody.
type createHostConfig struct {
	CpusetCpus  string        `json:",omitempty"`
	NetworkMode string        `json:",omitempty"`
	Mounts      []createMount `json:",omitempty"`
}

// createMount is one entry of HostConfig.Mounts.
type createMount struct {
	Type     string
	Source   string
	Target   string
	ReadOnly bool
}

// Create creates a container named name and returns its ID. A spec without
// labels gets Labels(""); a spec whose labels lack distcache-lab=1 is
// refused with ErrNotLabelled before anything is sent. Every mounted volume
// must exist and carry the lab label (ErrNotLabelled otherwise), or nothing
// is created.
func (c *Client) Create(ctx context.Context, name string, s ContainerSpec) (string, error) {
	labels, err := createLabels(s.Labels)
	if err != nil {
		return "", err
	}
	for _, m := range s.Mounts {
		exists, err := c.VolumeExists(ctx, m.Volume)
		if err != nil {
			return "", fmt.Errorf("docker: mount volume %q: %w", m.Volume, err)
		}
		if !exists {
			return "", fmt.Errorf("docker: mount volume %q: no such volume", m.Volume)
		}
	}
	body := createBody{
		Image:      s.Image,
		User:       s.User,
		Cmd:        s.Cmd,
		Entrypoint: s.Entrypoint,
		Env:        s.Env,
		Labels:     labels,
		HostConfig: createHostConfig{CpusetCpus: s.CpusetCpus, NetworkMode: s.Network},
	}
	for _, m := range s.Mounts {
		body.HostConfig.Mounts = append(body.HostConfig.Mounts, createMount{
			Type: "volume", Source: m.Volume, Target: m.Target, ReadOnly: m.ReadOnly,
		})
	}
	var out struct {
		ID string `json:"Id"`
	}
	q := url.Values{"name": {name}}
	if err := c.call(ctx, http.MethodPost, "/containers/create", q, body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// containerPath returns /containers/<id><suffix>.
func containerPath(id, suffix string) string {
	return "/containers/" + url.PathEscape(id) + suffix
}

// guardContainer inspects a container and returns ErrNotLabelled unless it
// carries the lab label. On success it returns the container's full ID, which
// the caller must use for its action: a name could point at another container
// between the inspection and the action.
func (c *Client) guardContainer(ctx context.Context, id string) (string, error) {
	var info struct {
		ID     string `json:"Id"`
		Config struct {
			Labels map[string]string
		}
	}
	if err := c.getJSON(ctx, containerPath(id, "/json"), nil, &info); err != nil {
		return "", err
	}
	if err := requireLabel(info.Config.Labels); err != nil {
		return "", err
	}
	if info.ID == "" {
		return "", fmt.Errorf("docker: inspecting %s: no Id in the answer", id)
	}
	return info.ID, nil
}

// Start starts a lab container. Starting a running one is not an error.
func (c *Client) Start(ctx context.Context, id string) error {
	id, err := c.guardContainer(ctx, id)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, containerPath(id, "/start"), nil, nil, nil)
}

// Stop stops a lab container, killing it after timeout. Stopping a stopped
// one is not an error. An unlabelled container is left alone.
func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	id, err := c.guardContainer(ctx, id)
	if err != nil {
		return err
	}
	q := url.Values{"t": {strconv.Itoa(int(timeout / time.Second))}}
	return c.call(ctx, http.MethodPost, containerPath(id, "/stop"), q, nil, nil)
}

// Remove force-removes a lab container but keeps its volumes. An
// unlabelled container is left alone.
func (c *Client) Remove(ctx context.Context, id string) error {
	id, err := c.guardContainer(ctx, id)
	if err != nil {
		return err
	}
	q := url.Values{"force": {"1"}, "v": {"0"}}
	return c.call(ctx, http.MethodDelete, containerPath(id, ""), q, nil, nil)
}

// Wait blocks until the container stops and returns its exit code.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	var out struct {
		StatusCode int
		Error      *struct {
			Message string
		}
	}
	q := url.Values{"condition": {"not-running"}}
	if err := c.call(ctx, http.MethodPost, containerPath(id, "/wait"), q, nil, &out); err != nil {
		return 0, err
	}
	if out.Error != nil && out.Error.Message != "" {
		return out.StatusCode, fmt.Errorf("docker: waiting for %s: %s", id, out.Error.Message)
	}
	return out.StatusCode, nil
}

// List returns the lab's containers, running or not, that match filters
// (engine filter name to one value, for example {"label":
// "distcache-lab.run=r1"} or {"name": "x"}). The distcache-lab=1 label
// filter is always added.
func (c *Client) List(ctx context.Context, filters map[string]string) ([]Object, error) {
	var raw []struct {
		ID     string `json:"Id"`
		Names  []string
		Labels map[string]string
	}
	q := url.Values{"all": {"1"}, "filters": {labelFilters(filters)}}
	if err := c.getJSON(ctx, "/containers/json", q, &raw); err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(raw))
	for _, r := range raw {
		name := ""
		if len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		out = append(out, Object{ID: r.ID, Name: name, Labels: r.Labels})
	}
	return out, nil
}

// Logs copies a container's output, demultiplexed, to stdout and stderr
// (either may be nil to drop that stream). With follow it returns when the
// container stops or ctx ends.
func (c *Client) Logs(ctx context.Context, id string, follow bool, stdout, stderr io.Writer) error {
	f := "0"
	if follow {
		f = "1"
	}
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "follow": {f}}
	resp, err := c.do(ctx, http.MethodGet, containerPath(id, "/logs"), q, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return demux(resp.Body, stdout, stderr)
}

// demux splits the engine's multiplexed stream: each frame is an 8-byte
// header (byte 0 the stream, 1 stdout and 2 stderr; bytes 4-7 the
// big-endian payload length) followed by the payload.
func demux(r io.Reader, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("docker: reading stream header: %w", err)
		}
		w := stdout
		if hdr[0] == 2 {
			w = stderr
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		if _, err := io.CopyN(w, r, n); err != nil {
			return fmt.Errorf("docker: reading stream frame: %w", err)
		}
	}
}

// Exec runs cmd in a lab container, waits for it and returns its output and
// exit code. An unlabelled container is refused.
func (c *Client) Exec(ctx context.Context, id string, cmd []string) (stdout, stderr string, exit int, err error) {
	id, err = c.guardContainer(ctx, id)
	if err != nil {
		return "", "", 0, err
	}
	in := struct {
		AttachStdout bool
		AttachStderr bool
		Cmd          []string
	}{true, true, cmd}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, http.MethodPost, containerPath(id, "/exec"), nil, in, &created); err != nil {
		return "", "", 0, err
	}
	execPath := "/exec/" + url.PathEscape(created.ID)
	start, _ := json.Marshal(struct{ Detach, Tty bool }{false, false})
	resp, err := c.do(ctx, http.MethodPost, execPath+"/start", nil, bytes.NewReader(start), "application/json")
	if err != nil {
		return "", "", 0, err
	}
	var outBuf, errBuf bytes.Buffer
	derr := demux(resp.Body, &outBuf, &errBuf)
	resp.Body.Close()
	if derr != nil {
		return outBuf.String(), errBuf.String(), 0, derr
	}
	var state struct {
		ExitCode int
		Running  bool
	}
	if err := c.getJSON(ctx, execPath+"/json", nil, &state); err != nil {
		return outBuf.String(), errBuf.String(), 0, err
	}
	if state.Running {
		return outBuf.String(), errBuf.String(), 0, fmt.Errorf("docker: exec %s still running after its stream closed", created.ID)
	}
	return outBuf.String(), errBuf.String(), state.ExitCode, nil
}

// PutArchive writes files (name to content, mode 0755) into dir of a lab
// container as a tar upload. An unlabelled container is refused.
func (c *Client) PutArchive(ctx context.Context, id, dir string, files map[string][]byte) error {
	id, err := c.guardContainer(ctx, id)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range names {
		data := files[name]
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Now()}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	q := url.Values{"path": {dir}}
	resp, err := c.do(ctx, http.MethodPut, containerPath(id, "/archive"), q, &buf, "application/x-tar")
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

// maxGetFile bounds the file GetFile reads; it reads small marker files.
const maxGetFile = 1 << 20

// GetFile returns the content of the regular file at path in a lab
// container, which need not be running (a created container sees its
// volumes). A missing path is an error IsNotFound reports; a file over
// 1 MiB, or a path that is not a regular file, is an error too. An
// unlabelled container is refused.
func (c *Client) GetFile(ctx context.Context, id, path string) ([]byte, error) {
	id, err := c.guardContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	q := url.Values{"path": {path}}
	resp, err := c.do(ctx, http.MethodGet, containerPath(id, "/archive"), q, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	tr := tar.NewReader(resp.Body)
	hdr, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("docker: reading %s from %s: %w", path, id, err)
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("docker: %s in %s is not a regular file", path, id)
	}
	if hdr.Size > maxGetFile {
		return nil, fmt.Errorf("docker: %s in %s has %d bytes, more than %d", path, id, hdr.Size, maxGetFile)
	}
	b, err := io.ReadAll(tr)
	if err != nil {
		return nil, fmt.Errorf("docker: reading %s from %s: %w", path, id, err)
	}
	return b, nil
}

// MemUsage returns a container's memory use in bytes as the docker CLI
// counts it: memory_stats.usage minus the inactive page cache
// (stats.inactive_file on cgroup v2, stats.total_inactive_file on v1) when
// present.
func (c *Client) MemUsage(ctx context.Context, id string) (uint64, error) {
	var s struct {
		MemoryStats struct {
			Usage uint64            `json:"usage"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
	}
	q := url.Values{"stream": {"false"}}
	if err := c.getJSON(ctx, containerPath(id, "/stats"), q, &s); err != nil {
		return 0, err
	}
	usage := s.MemoryStats.Usage
	inactive, ok := s.MemoryStats.Stats["inactive_file"]
	if !ok {
		inactive = s.MemoryStats.Stats["total_inactive_file"]
	}
	if inactive <= usage {
		usage -= inactive
	}
	return usage, nil
}
