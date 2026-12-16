// The cluster-* settings of cluster mode.

package config

import (
	"errors"
	"math"
	"net/netip"
	"strconv"
	"sync/atomic"
)

// DefaultClusterConfigFile is the default of cluster-config-file.
const DefaultClusterConfigFile = "nodes.conf"

// ClusterSettings holds the cluster-* directives. Enabled, ConfigFile and
// Port are fixed at startup (guarded by Config's mutex while parsing); the
// others change at run time through CONFIG SET.
type ClusterSettings struct {
	// Enabled is cluster-enabled.
	Enabled bool
	// ConfigFile is cluster-config-file, relative to dir unless absolute.
	ConfigFile string
	// Port is cluster-port, the bus port; 0 means the data port + 10000.
	Port int
	// AnnounceIP is cluster-announce-ip (guarded by Config's mutex; read it
	// with Config.ClusterAnnounceIP).
	AnnounceIP string

	// NodeTimeout is cluster-node-timeout in milliseconds.
	NodeTimeout atomic.Int64
	// AnnouncePort and AnnounceBusPort are cluster-announce-port and
	// cluster-announce-bus-port; 0 means the real port. AnnouncePort
	// replaces only the plain port, whatever tls-cluster says.
	AnnouncePort, AnnounceBusPort atomic.Int64
	// AnnounceTLSPort is cluster-announce-tls-port, the client port
	// announced instead of tls-port, whatever tls-cluster says; 0 means
	// tls-port.
	AnnounceTLSPort atomic.Int64
	// RequireFullCoverage is cluster-require-full-coverage.
	RequireFullCoverage atomic.Bool
	// ReplicaNoFailover is cluster-replica-no-failover.
	ReplicaNoFailover atomic.Bool
}

// ClusterAnnounceIP returns cluster-announce-ip.
func (c *Config) ClusterAnnounceIP() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Cluster.AnnounceIP
}

// registerClusterParams registers the cluster-* parameters with their
// defaults.
func (c *Config) registerClusterParams() {
	cl := &c.Cluster
	cl.ConfigFile = DefaultClusterConfigFile
	cl.NodeTimeout.Store(15000)
	cl.RequireFullCoverage.Store(true)

	c.add("cluster-enabled", false, func(c *Config) string { return yesno(c.Cluster.Enabled) },
		func(c *Config, v string) error {
			b, err := parseYesNo(v)
			if err != nil {
				return err
			}
			c.Cluster.Enabled = b
			return nil
		})
	c.add("cluster-config-file", false, func(c *Config) string { return c.Cluster.ConfigFile },
		func(c *Config, v string) error {
			if v == "" {
				return errors.New("cluster-config-file can't be empty")
			}
			c.Cluster.ConfigFile = v
			return nil
		})
	c.add("cluster-port", false, func(c *Config) string { return strconv.Itoa(c.Cluster.Port) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return errors.New("argument must be between 0 and 65535 inclusive")
			}
			c.Cluster.Port = n
			return nil
		})
	c.add("cluster-announce-ip", true, func(c *Config) string { return c.Cluster.AnnounceIP },
		func(c *Config, v string) error {
			if v != "" {
				if _, err := netip.ParseAddr(v); err != nil {
					return errors.New("argument must be an IP address")
				}
			}
			c.Cluster.AnnounceIP = v
			return nil
		})
	c.intParam("cluster-node-timeout", &cl.NodeTimeout, 0, math.MaxInt64)
	c.intParam("cluster-announce-port", &cl.AnnouncePort, 0, 65535)
	c.intParam("cluster-announce-bus-port", &cl.AnnounceBusPort, 0, 65535)
	c.intParam("cluster-announce-tls-port", &cl.AnnounceTLSPort, 0, 65535)
	c.boolParam("cluster-require-full-coverage", &cl.RequireFullCoverage)
	c.boolParam("cluster-replica-no-failover", &cl.ReplicaNoFailover)
}
