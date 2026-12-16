// Package config holds the settings of distcache-lab serve: where it listens,
// where it keeps its data, how it reaches Docker, which images and CPU sets
// it uses, and its login password. Values come from defaults, then the
// DISTCACHE_LAB_* environment, then command-line flags.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Defaults for every setting.
const (
	DefaultListen       = "127.0.0.1:7480"
	DefaultDataDir      = "./lab-data"
	DefaultDockerSocket = "/var/run/docker.sock"
	DefaultBinDir       = "/usr/local/lib/distcache-lab"
	DefaultRedisImage   = "redis:8.12.2"
	DefaultServerCPUs   = "0-3"
	DefaultLoadCPUs     = "4-7"
)

// Config is the resolved configuration of distcache-lab serve.
type Config struct {
	// Listen is the host:port of the web UI.
	Listen string
	// DataDir holds run records and the generated password.
	DataDir string
	// DockerSocket is the path of the Docker Engine unix socket.
	DockerSocket string
	// BinDir holds the Linux distcache-server and distcache-lab binaries
	// uploaded into the target containers.
	BinDir string
	// RedisImage is the image every target and load container uses.
	RedisImage string
	// ServerCPUs is the CPU set (cpuset syntax) the servers are pinned to.
	ServerCPUs string
	// LoadCPUs is the CPU set the load generator is pinned to.
	LoadCPUs string
	// Password is the login password; empty means none was given.
	Password string
	// PasswordFile is the file Password was read from, if any.
	PasswordFile string
}

// Parse resolves the configuration from defaults, then getenv
// (DISTCACHE_LAB_LISTEN, _DATA, _DOCKER_SOCKET, _BIN_DIR, _REDIS_IMAGE,
// _SERVER_CPUS, _LOAD_CPUS, _PASSWORD, _PASSWORD_FILE), then args (the flags
// after the serve subcommand). The password sources are, in order, a password
// file (flag or DISTCACHE_LAB_PASSWORD_FILE) then DISTCACHE_LAB_PASSWORD; the
// later one wins, so a non-empty DISTCACHE_LAB_PASSWORD beats any file. A
// password file must not be empty. The server and load CPU sets must parse and must
// not overlap. With -h or --help it returns an error wrapping flag.ErrHelp.
func Parse(args []string, getenv func(string) string) (Config, error) {
	c := Config{
		Listen:       envOr(getenv, "DISTCACHE_LAB_LISTEN", DefaultListen),
		DataDir:      envOr(getenv, "DISTCACHE_LAB_DATA", DefaultDataDir),
		DockerSocket: envOr(getenv, "DISTCACHE_LAB_DOCKER_SOCKET", DefaultDockerSocket),
		BinDir:       envOr(getenv, "DISTCACHE_LAB_BIN_DIR", DefaultBinDir),
		RedisImage:   envOr(getenv, "DISTCACHE_LAB_REDIS_IMAGE", DefaultRedisImage),
		ServerCPUs:   envOr(getenv, "DISTCACHE_LAB_SERVER_CPUS", DefaultServerCPUs),
		LoadCPUs:     envOr(getenv, "DISTCACHE_LAB_LOAD_CPUS", DefaultLoadCPUs),
		PasswordFile: getenv("DISTCACHE_LAB_PASSWORD_FILE"),
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.Listen, "listen", c.Listen, "host:port of the web UI")
	fs.StringVar(&c.DataDir, "data", c.DataDir, "directory for run records and the generated password")
	fs.StringVar(&c.DockerSocket, "docker-socket", c.DockerSocket, "Docker Engine unix socket")
	fs.StringVar(&c.BinDir, "bin-dir", c.BinDir, "directory with the Linux distcache-server and distcache-lab binaries")
	fs.StringVar(&c.RedisImage, "redis-image", c.RedisImage, "image for targets and load containers")
	fs.StringVar(&c.ServerCPUs, "server-cpus", c.ServerCPUs, "CPU set for the servers")
	fs.StringVar(&c.LoadCPUs, "load-cpus", c.LoadCPUs, "CPU set for the load generator")
	fs.StringVar(&c.PasswordFile, "password-file", c.PasswordFile, "file holding the login password")
	if err := fs.Parse(args); err != nil {
		return Config{}, fmt.Errorf("serve: %w", err)
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("serve: unexpected argument %q", fs.Arg(0))
	}

	if envPassword := getenv("DISTCACHE_LAB_PASSWORD"); envPassword != "" {
		c.Password = envPassword
	} else if c.PasswordFile != "" {
		b, err := os.ReadFile(c.PasswordFile)
		if err != nil {
			// The os error names the path and nothing else; the password
			// from the environment is never part of it.
			return Config{}, fmt.Errorf("password file: %w", err)
		}
		c.Password = strings.TrimRight(string(b), "\r\n")
		if c.Password == "" {
			return Config{}, fmt.Errorf("password file %s is empty", c.PasswordFile)
		}
	}

	server, err := ParseCPUSet(c.ServerCPUs)
	if err != nil {
		return Config{}, fmt.Errorf("server CPUs: %w", err)
	}
	load, err := ParseCPUSet(c.LoadCPUs)
	if err != nil {
		return Config{}, fmt.Errorf("load CPUs: %w", err)
	}
	if cpu, ok := firstCommon(server, load); ok {
		return Config{}, fmt.Errorf("server CPUs %q and load CPUs %q share CPU %d", c.ServerCPUs, c.LoadCPUs, cpu)
	}
	return c, nil
}

// Loopback reports whether the host part of Listen is a loopback name
// (127.0.0.1, ::1 or localhost), so only this machine can reach the UI.
func (c Config) Loopback() bool {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return false
	}
	switch host {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	return false
}

// ParseCPUSet parses a cpuset list such as "0-3" or "0,2,4-5" into sorted,
// unique CPU numbers. Empty input, a reversed range, a CPU above 4095 and
// anything that is not a non-negative number are errors.
func ParseCPUSet(s string) ([]int, error) {
	if s == "" {
		return nil, errors.New("empty CPU set")
	}
	seen := make(map[int]bool)
	for part := range strings.SplitSeq(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		first, err := parseCPU(lo, s)
		if err != nil {
			return nil, err
		}
		last := first
		if isRange {
			if last, err = parseCPU(hi, s); err != nil {
				return nil, err
			}
			if last < first {
				return nil, fmt.Errorf("CPU set %q: range %q runs backwards", s, part)
			}
		}
		for cpu := first; cpu <= last; cpu++ {
			seen[cpu] = true
		}
	}
	cpus := make([]int, 0, len(seen))
	for cpu := range seen {
		cpus = append(cpus, cpu)
	}
	sort.Ints(cpus)
	return cpus, nil
}

// maxCPU is the highest CPU number accepted in a CPU set.
const maxCPU = 4095

// parseCPU parses one CPU number of the set s.
func parseCPU(field, s string) (int, error) {
	n, err := strconv.Atoi(field)
	if err != nil || n < 0 || field != strconv.Itoa(n) {
		return 0, fmt.Errorf("CPU set %q: %q is not a CPU number", s, field)
	}
	if n > maxCPU {
		return 0, fmt.Errorf("CPU set %q: CPU %d is above %d", s, n, maxCPU)
	}
	return n, nil
}

// firstCommon returns the smallest CPU in both sorted sets.
func firstCommon(a, b []int) (int, bool) {
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			return a[i], true
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return 0, false
}

// envOr returns getenv(key), or def when it is empty.
func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}
