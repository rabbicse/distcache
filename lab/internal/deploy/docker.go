// This file is the Docker deployer: it runs targets and load containers on
// the local Docker engine through package docker, which refuses to touch
// any object without the distcache-lab=1 label.

package deploy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/docker"
)

// Deployment constants.
const (
	// ServerPort is the port every target listens on.
	ServerPort = "6379"
	// DatasetsVolume is the volume prepared datasets live in.
	DatasetsVolume = "distcache-lab-datasets"
	// DatasetsMount is where load containers see the datasets volume.
	DatasetsMount = "/data"
	// DefaultReadyTimeout is how long Up waits for a node to answer PING.
	DefaultReadyTimeout = 30 * time.Second

	// labelRole marks a run container's role: primary, replica or load.
	labelRole = "distcache-lab.role"
	// removeTimeout bounds removals done after the caller's context ended.
	removeTimeout = 30 * time.Second
	// stderrTail is how much of a load container's stderr an error keeps.
	stderrTail = 4 << 10
	// logLines is how many log lines a readiness timeout reports.
	logLines = 20
)

// serverFlags are the flags every target starts with.
var serverFlags = []string{"--port", ServerPort, "--bind", "0.0.0.0", "--protected-mode", "no", "--save", "", "--appendonly", "no"}

// distCacheFlags are added for DistCache targets.
var distCacheFlags = []string{"--web-port", "0", "--allow-no-auth", "yes"}

// Docker is a Deployer on the local Docker engine.
type Docker struct {
	c   *docker.Client
	cfg config.Config

	// readyTimeout is how long Up waits for PONG from each node.
	readyTimeout time.Duration
	// binMu serializes creating the binary volume and guards binReady.
	binMu sync.Mutex
	// binReady holds the binary volumes whose marker this process has
	// checked or written.
	binReady map[string]bool
}

// Docker implements Deployer.
var _ Deployer = (*Docker)(nil)

// NewDocker returns a deployer that uses c, whose API version must already
// be negotiated, with the images, CPU sets and bin directory of cfg.
func NewDocker(c *docker.Client, cfg config.Config) *Docker {
	return &Docker{c: c, cfg: cfg, readyTimeout: DefaultReadyTimeout, binReady: map[string]bool{}}
}

// NetworkName returns the name of a run's network.
func NetworkName(runID string) string { return "distcache-lab-" + runID }

// ContainerName returns the name of a server container.
func ContainerName(runID string, index int, role string) string {
	return fmt.Sprintf("distcache-lab-%s-%d-%s", runID, index, role)
}

// Up deploys t: pulls the image if it is missing, makes sure the binary
// volume exists, creates the run's network, then creates and starts the
// nodes (the primary, then for ShapePrimaryReplica a replica started with
// --replicaof <primary> 6379, both on the same server CPU set), waits until
// each answers PING and every replica reports master_link_status:up, and
// reads the server version. Any failure after the network exists removes
// everything of the run.
func (d *Docker) Up(ctx context.Context, t Topology) (ep Endpoints, err error) {
	switch t.Shape {
	case ShapeSingle, ShapePrimaryReplica:
	case ShapeCluster3:
		return Endpoints{}, errors.New("cluster3 is not built yet")
	default:
		return Endpoints{}, fmt.Errorf("unknown topology shape %q", t.Shape)
	}
	if t.RunID == "" {
		return Endpoints{}, errors.New("topology has no run ID")
	}
	if t.Target.Kind != KindRedis && t.Target.Kind != KindDistCache {
		return Endpoints{}, fmt.Errorf("unknown target kind %q", t.Target.Kind)
	}
	image := t.Image
	if image == "" {
		image = d.cfg.RedisImage
	}
	cpus := t.ServerCPUs
	if cpus == "" {
		cpus = d.cfg.ServerCPUs
	}

	if err := d.ensureImage(ctx, image); err != nil {
		return Endpoints{}, err
	}
	img, err := d.c.ImageInspect(ctx, image)
	if err != nil {
		return Endpoints{}, fmt.Errorf("image %s: %w", image, err)
	}
	ep.ImageDigest = img.ID
	if len(img.RepoDigests) > 0 {
		ep.ImageDigest = img.RepoDigests[0]
	}
	binVol, err := d.EnsureBinVolume(ctx)
	if err != nil {
		return Endpoints{}, err
	}

	ep.Network = NetworkName(t.RunID)
	if err := d.ensureNetwork(ctx, ep.Network, t.RunID); err != nil {
		return Endpoints{}, err
	}
	defer func() {
		if err != nil {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
			defer cancel()
			if derr := d.Down(dctx, t.RunID); derr != nil {
				err = fmt.Errorf("%w (and removing the run: %v)", err, derr)
			}
		}
	}()

	roles := []string{"primary"}
	if t.Shape == ShapePrimaryReplica {
		roles = append(roles, "replica")
	}
	for _, role := range roles {
		var extra []string
		if role == "replica" {
			extra = []string{"--replicaof", ep.Nodes[0].Name, ServerPort}
		}
		n, cmdLine, err := d.startNode(ctx, t, role, image, cpus, ep.Network, binVol, extra)
		if err != nil {
			return Endpoints{}, err
		}
		ep.Commands = append(ep.Commands, cmdLine)
		ep.Nodes = append(ep.Nodes, n)
	}
	for _, n := range ep.Nodes {
		if err := d.waitReady(ctx, n); err != nil {
			return Endpoints{}, err
		}
	}
	for _, n := range ep.Nodes[1:] {
		if err := d.waitLinkUp(ctx, n); err != nil {
			return Endpoints{}, err
		}
	}

	info, err := d.Exec(ctx, ep.Nodes[0], []string{"redis-cli", "-p", ServerPort, "INFO", "server"})
	if err != nil {
		return Endpoints{}, fmt.Errorf("reading the server version: %w", err)
	}
	ep.Version = InfoField(info, "distcache_version")
	if ep.Version == "" {
		ep.Version = InfoField(info, "redis_version")
	}
	return ep, nil
}

// ensureNetwork creates the run's network unless the lab already made one
// of that name for the same run. A foreign network of that name makes the
// create fail with a conflict and stays untouched.
func (d *Docker) ensureNetwork(ctx context.Context, name, runID string) error {
	nets, err := d.c.ListNetworks(ctx)
	if err != nil {
		return fmt.Errorf("network %s: %w", name, err)
	}
	for _, n := range nets {
		if n.Name == name && n.Labels[docker.LabelRun] == runID {
			return nil
		}
	}
	if _, err := d.c.CreateNetwork(ctx, name, docker.Labels(runID)); err != nil {
		return fmt.Errorf("network %s: %w", name, err)
	}
	return nil
}

// serverCmd returns the command line of a target's server, with extra
// (such as --replicaof) after the target's flags.
func serverCmd(t TargetSpec, extra []string) []string {
	program := "redis-server"
	if t.Kind == KindDistCache {
		program = BinMount + "/" + serverBinary
	}
	cmd := append([]string{program}, ServerFlags(t)...)
	return append(cmd, extra...)
}

// ServerFlags returns every flag a server of target t starts with: the
// common flags, the DistCache flags for a DistCache target, then the
// target's own flags. A replica adds --replicaof after them.
func ServerFlags(t TargetSpec) []string {
	flags := append([]string(nil), serverFlags...)
	if t.Kind == KindDistCache {
		flags = append(flags, distCacheFlags...)
	}
	return append(flags, t.Flags...)
}

// startNode creates and starts one server container, whose server gets
// extra after the target's flags, and returns its node and equivalent
// command line.
func (d *Docker) startNode(ctx context.Context, t Topology, role, image, cpus, network, binVol string, extra []string) (Node, string, error) {
	name := ContainerName(t.RunID, t.Index, role)
	labels := docker.Labels(t.RunID)
	labels[labelRole] = role
	spec := docker.ContainerSpec{
		Image:      image,
		User:       "redis",
		CpusetCpus: cpus,
		Network:    network,
		Cmd:        serverCmd(t.Target, extra),
		Labels:     labels,
		Mounts:     []docker.Mount{{Volume: binVol, Target: BinMount, ReadOnly: true}},
	}
	cmdLine := docker.RunCommand(name, spec)
	id, err := d.c.Create(ctx, name, spec)
	if err != nil {
		return Node{}, "", fmt.Errorf("container %s: %w", name, err)
	}
	if err := d.c.Start(ctx, id); err != nil {
		return Node{}, "", fmt.Errorf("starting %s: %w", name, err)
	}
	n := Node{Role: role, Host: "local", Name: name, ID: id, Addr: name + ":" + ServerPort, CPUs: cpus}
	return n, cmdLine, nil
}

// waitReady runs redis-cli PING in n every 100ms until it answers PONG or
// the ready timeout passes; the timeout error carries the node's last log
// lines.
func (d *Docker) waitReady(ctx context.Context, n Node) error {
	deadline := time.Now().Add(d.readyTimeout)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last error
	for {
		out, err := d.Exec(ctx, n, []string{"redis-cli", "-p", ServerPort, "PING"})
		if err == nil && strings.TrimSpace(out) == "PONG" {
			return nil
		}
		last = err
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("%s did not answer PING within %s", n.Name, d.readyTimeout)
			if last != nil {
				msg += fmt.Sprintf(" (last error: %v)", last)
			}
			if logs := d.lastLogLines(ctx, n.ID, logLines); logs != "" {
				msg += "; last log lines:\n" + logs
			}
			return errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// lastLogLines returns the last n lines of a container's output, or "" when
// the logs cannot be read.
func (d *Docker) lastLogLines(ctx context.Context, id string, n int) string {
	var buf bytes.Buffer
	if err := d.c.Logs(ctx, id, false, &buf, &buf); err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ensureImage pulls image unless it is already present.
func (d *Docker) ensureImage(ctx context.Context, image string) error {
	if _, err := d.c.ImageInspect(ctx, image); err == nil {
		return nil
	}
	if err := d.c.Pull(ctx, image); err != nil {
		return fmt.Errorf("pulling %s: %w", image, err)
	}
	return nil
}

// Down removes every lab container and network labelled with runID.
// Volumes are kept.
func (d *Docker) Down(ctx context.Context, runID string) error {
	if runID == "" {
		return errors.New("down: empty run ID")
	}
	var errs []error
	cs, err := d.c.List(ctx, map[string]string{"label": docker.LabelRun + "=" + runID})
	if err != nil {
		return fmt.Errorf("listing containers of run %s: %w", runID, err)
	}
	for _, c := range cs {
		if err := d.c.Remove(ctx, c.ID); err != nil && !docker.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing %s: %w", c.Name, err))
		}
	}
	nets, err := d.c.ListNetworks(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("listing networks: %w", err))...)
	}
	for _, n := range nets {
		if n.Labels[docker.LabelRun] != runID {
			continue
		}
		if err := d.c.RemoveNetwork(ctx, n.ID); err != nil && !docker.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing network %s: %w", n.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Stats returns the container memory use and INFO used_memory of every
// server of the run, sorted by container name.
func (d *Docker) Stats(ctx context.Context, runID string) ([]NodeStats, error) {
	cs, err := d.c.List(ctx, map[string]string{"label": docker.LabelRun + "=" + runID})
	if err != nil {
		return nil, err
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	var out []NodeStats
	for _, c := range cs {
		role := c.Labels[labelRole]
		if role != "primary" && role != "replica" {
			continue
		}
		mem, err := d.c.MemUsage(ctx, c.ID)
		if err != nil {
			return nil, fmt.Errorf("stats of %s: %w", c.Name, err)
		}
		info, err := d.Exec(ctx, Node{Name: c.Name, ID: c.ID}, []string{"redis-cli", "-p", ServerPort, "INFO", "memory"})
		if err != nil {
			return nil, fmt.Errorf("INFO memory of %s: %w", c.Name, err)
		}
		used, err := strconv.ParseUint(InfoField(info, "used_memory"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("INFO memory of %s: used_memory: %w", c.Name, err)
		}
		out = append(out, NodeStats{Node: c.Name, ContainerMemBytes: mem, UsedMemory: used})
	}
	return out, nil
}

// Host describes the Docker host. The CPU model comes from a one-shot
// labelled container reading /proc/cpuinfo; it is empty where the file has
// no "model name" line, as on arm64.
func (d *Docker) Host(ctx context.Context) (HostInfo, error) {
	info, err := d.c.Info(ctx)
	if err != nil {
		return HostInfo{}, err
	}
	h := HostInfo{
		Name:          info.Name,
		Kernel:        info.KernelVersion,
		DockerVersion: info.ServerVersion,
		Arch:          info.Architecture,
		CPUs:          info.NCPU,
		MemBytes:      info.MemTotal,
	}
	out, err := d.oneShot(ctx, []string{"sh", "-c", "grep -m1 'model name' /proc/cpuinfo"})
	if err != nil {
		return h, fmt.Errorf("reading the CPU model: %w", err)
	}
	if _, model, ok := strings.Cut(out, ":"); ok {
		h.CPUModel = strings.TrimSpace(model)
	}
	return h, nil
}

// oneShot runs cmd in a throwaway labelled container from the Redis image
// and returns its standard output; the exit code is ignored.
func (d *Docker) oneShot(ctx context.Context, cmd []string) (string, error) {
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return "", err
	}
	name := "distcache-lab-probe-" + randomSuffix()
	id, err := d.c.Create(ctx, name, docker.ContainerSpec{Image: d.cfg.RedisImage, Cmd: cmd, Labels: docker.Labels("")})
	if err != nil {
		return "", err
	}
	defer d.removeDetached(ctx, id)
	if err := d.c.Start(ctx, id); err != nil {
		return "", err
	}
	if _, err := d.c.Wait(ctx, id); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := d.c.Logs(ctx, id, false, &out, nil); err != nil {
		return "", err
	}
	return out.String(), nil
}

// removeDetached removes a lab container even when ctx has ended.
func (d *Docker) removeDetached(ctx context.Context, id string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	_ = d.c.Remove(rctx, id)
}

// Exec runs cmd in n and returns its standard output. A non-zero exit is an
// error carrying the command's standard error (or output).
func (d *Docker) Exec(ctx context.Context, n Node, cmd []string) (string, error) {
	if len(cmd) == 0 {
		return "", errors.New("exec: empty command")
	}
	stdout, stderr, code, err := d.c.Exec(ctx, n.ID, cmd)
	if err != nil {
		return stdout, fmt.Errorf("exec %s in %s: %w", cmd[0], n.Name, err)
	}
	if code != 0 {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		return stdout, fmt.Errorf("exec %s in %s exited %d: %s", cmd[0], n.Name, code, msg)
	}
	return stdout, nil
}

// RunLoad creates the load container (labelled with the run, pinned to the
// load CPUs, the binary volume read-only at /opt/distcache and, with
// DatasetMount, the datasets volume read-only at /data), streams its
// standard output to stdout until it exits and removes it. A non-zero exit
// is an error carrying the last 4 KiB of its standard error. The returned
// command line is the equivalent `docker run`.
func (d *Docker) RunLoad(ctx context.Context, s LoadSpec, stdout io.Writer) (string, error) {
	if len(s.Cmd) == 0 {
		return "", errors.New("load: empty command")
	}
	if s.RunID == "" {
		return "", errors.New("load: empty run ID")
	}
	cmd := append([]string(nil), s.Cmd...)
	if cmd[0] == labBinary {
		cmd[0] = BinMount + "/" + labBinary
	}
	cpus := s.LoadCPUs
	if cpus == "" {
		cpus = d.cfg.LoadCPUs
	}
	name := s.Name
	if name == "" {
		name = "distcache-lab-" + s.RunID + "-load"
	}
	if err := d.ensureImage(ctx, d.cfg.RedisImage); err != nil {
		return "", err
	}
	binVol, err := d.EnsureBinVolume(ctx)
	if err != nil {
		return "", err
	}
	mounts := []docker.Mount{{Volume: binVol, Target: BinMount, ReadOnly: true}}
	if s.DatasetMount {
		// Checked first: the engine would otherwise create an unlabelled
		// volume of that name on the fly.
		ok, err := d.c.VolumeExists(ctx, DatasetsVolume)
		if err != nil {
			return "", fmt.Errorf("volume %s: %w", DatasetsVolume, err)
		}
		if !ok {
			return "", fmt.Errorf("volume %s does not exist: prepare a dataset first", DatasetsVolume)
		}
		mounts = append(mounts, docker.Mount{Volume: DatasetsVolume, Target: DatasetsMount, ReadOnly: true})
	}
	labels := docker.Labels(s.RunID)
	labels[labelRole] = "load"
	spec := docker.ContainerSpec{
		Image:      d.cfg.RedisImage,
		User:       "redis",
		CpusetCpus: cpus,
		Network:    s.Network,
		Cmd:        cmd,
		Labels:     labels,
		Mounts:     mounts,
	}
	cmdLine := docker.RunCommand(name, spec)
	id, err := d.c.Create(ctx, name, spec)
	if err != nil {
		return cmdLine, fmt.Errorf("container %s: %w", name, err)
	}
	defer d.removeDetached(ctx, id)
	if err := d.c.Start(ctx, id); err != nil {
		return cmdLine, fmt.Errorf("starting %s: %w", name, err)
	}
	if stdout == nil {
		stdout = io.Discard
	}
	tail := &tailBuffer{max: stderrTail}
	logErr := d.c.Logs(ctx, id, true, stdout, tail)
	code, err := d.c.Wait(ctx, id)
	if err != nil {
		return cmdLine, fmt.Errorf("waiting for %s: %w", name, err)
	}
	if logErr != nil {
		return cmdLine, fmt.Errorf("reading the output of %s: %w", name, logErr)
	}
	if code != 0 {
		return cmdLine, fmt.Errorf("load %s exited %d: %s", s.Cmd[0], code, strings.TrimSpace(tail.String()))
	}
	return cmdLine, nil
}

// Cleanup removes every lab container and network that belongs to a run,
// whatever the run, and returns how many it removed. Volumes are kept.
func (d *Docker) Cleanup(ctx context.Context) (int, error) {
	removed := 0
	var errs []error
	cs, err := d.c.List(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("listing containers: %w", err)
	}
	for _, c := range cs {
		if c.Labels[docker.LabelRun] == "" {
			continue
		}
		if err := d.c.Remove(ctx, c.ID); err != nil && !docker.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing %s: %w", c.Name, err))
			continue
		}
		removed++
	}
	nets, err := d.c.ListNetworks(ctx)
	if err != nil {
		return removed, errors.Join(append(errs, fmt.Errorf("listing networks: %w", err))...)
	}
	for _, n := range nets {
		if n.Labels[docker.LabelRun] == "" {
			continue
		}
		if err := d.c.RemoveNetwork(ctx, n.ID); err != nil && !docker.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing network %s: %w", n.Name, err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

// Write implements io.Writer.
func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

// String returns the kept bytes.
func (b *tailBuffer) String() string { return string(b.buf) }

// randomSuffix returns 12 random hex digits for throwaway container names.
func randomSuffix() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
