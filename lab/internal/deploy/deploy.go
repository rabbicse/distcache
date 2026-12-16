// Package deploy starts and stops the servers a benchmark run measures and
// the load containers that drive them. Deployer is the interface the
// scheduler uses; Docker implements it on the local Docker engine, and a
// later agent deployer implements the same interface on remote hosts.
package deploy

import (
	"context"
	"io"
)

// Kind is the server software of a target.
type Kind string

// Server kinds.
const (
	// KindRedis is redis-server from the Redis image.
	KindRedis Kind = "redis"
	// KindDistCache is distcache-server from the lab's binary volume.
	KindDistCache Kind = "distcache"
)

// Shape is the layout of the servers of one target.
type Shape string

// Topology shapes.
const (
	// ShapeSingle is one primary.
	ShapeSingle Shape = "single"
	// ShapePrimaryReplica is one primary and one replica of it.
	ShapePrimaryReplica Shape = "primary+replica"
	// ShapeCluster3 is a three-primary cluster; declared, not built yet.
	ShapeCluster3 Shape = "cluster3"
)

// TargetSpec is one server configuration a run measures.
type TargetSpec struct {
	// Label is the name shown and stored, for example "Redis 8.4 default".
	Label string
	// Kind is the server software.
	Kind Kind
	// Flags are added after the common server flags.
	Flags []string
}

// Topology is what Up deploys: one target in one shape for one run.
type Topology struct {
	// RunID names the run; every object carries it as a label.
	RunID string
	// Index makes names unique per target per repeat within the run.
	Index int
	// Shape is the server layout.
	Shape Shape
	// Target is the server configuration.
	Target TargetSpec
	// Image is the server image; empty means the configured Redis image.
	Image string
	// ServerCPUs is the CPU set of the servers; empty means the
	// configured one.
	ServerCPUs string
}

// Node is one deployed server.
type Node struct {
	// Role is "primary" or "replica".
	Role string
	// Host is where the node runs; "local" for the Docker deployer.
	Host string
	// Name is the container name.
	Name string
	// ID is the container ID.
	ID string
	// Addr is "<name>:6379", reachable from the run's network.
	Addr string
	// CPUs is the CPU set the node is pinned to; the primary and replica
	// of one target share it, as servers on one host would.
	CPUs string
}

// Endpoints describes a deployed topology.
type Endpoints struct {
	// Network is the network the nodes and load containers share.
	Network string
	// Nodes are the servers, primary first.
	Nodes []Node
	// ImageDigest is the server image's repo digest (or ID without one).
	ImageDigest string
	// BinVolume and BinSHA256 name the binary volume the nodes mount and
	// the sha256 of the binaries in it (distcache-server followed by
	// distcache-lab): for a DistCache target, the build that ran.
	BinVolume, BinSHA256 string
	// Version is the server version from INFO server: distcache_version
	// when present, else redis_version.
	Version string
	// Commands are the equivalent `docker run` command lines, one per
	// node.
	Commands []string
}

// NodeStats is the memory use of one node.
type NodeStats struct {
	// Node is the container name.
	Node string
	// ContainerMemBytes is the container's memory use as docker stats
	// counts it.
	ContainerMemBytes uint64
}

// HostInfo describes the machine the servers run on.
type HostInfo struct {
	Name          string
	CPUModel      string
	Kernel        string
	DockerVersion string
	Arch          string
	CPUs          int
	MemBytes      int64
}

// LoadSpec describes one load container.
type LoadSpec struct {
	// RunID names the run the container belongs to; the container is
	// named distcache-lab-<RunID>-load.
	RunID string
	// Network is the run's network.
	Network string
	// LoadCPUs is the CPU set of the load container; empty means the
	// configured one.
	LoadCPUs string
	// Cmd is the command; Cmd[0] is distcache-lab (run from the binary
	// volume) or redis-benchmark.
	Cmd []string
	// DatasetMount mounts the datasets volume read-only at /data.
	DatasetMount bool
}

// Deployer deploys targets and runs load against them.
type Deployer interface {
	// Up deploys t and returns once every node answers PING.
	Up(ctx context.Context, t Topology) (Endpoints, error)
	// Down removes every container and network of the run.
	Down(ctx context.Context, runID string) error
	// Stats returns the memory use of every node of the run.
	Stats(ctx context.Context, runID string) ([]NodeStats, error)
	// Host describes the machine the servers run on.
	Host(ctx context.Context) (HostInfo, error)
	// Exec runs cmd on node n and returns its standard output.
	Exec(ctx context.Context, n Node, cmd []string) (string, error)
	// RunLoad runs a load container to completion, streaming its standard
	// output to stdout, and returns its equivalent command line.
	RunLoad(ctx context.Context, s LoadSpec, stdout io.Writer) (cmdLine string, err error)
	// Cleanup removes every run-scoped container and network the lab
	// left behind and returns how many it removed.
	Cleanup(ctx context.Context) (removed int, err error)
}
