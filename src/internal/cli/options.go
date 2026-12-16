// Command-line options: the redis-cli-compatible flag set, its parsing
// rules (options first, the command after the first non-option word) and
// the redis:// URI syntax.

package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Version is the distcache-cli version. Release builds stamp it with
// -ldflags "-X github.com/rabbicse/distcache/src/internal/cli.Version=x.y.z";
// it matches the server's version by default.
var Version = "2.1.0"

// Options holds everything the command line selects.
type Options struct {
	// Host, Port and Socket address the server; Socket wins when set.
	Host   string
	Port   int
	Socket string
	// Network is "tcp", or "tcp4"/"tcp6" with -4/-6.
	Network string
	// ConnectTimeout bounds the dial (-t); zero means no limit.
	ConnectTimeout time.Duration

	// User and Password authenticate after connecting. HasPassword is set
	// when any source supplied a password, even an empty one.
	User        string
	Password    string
	HasPassword bool
	// AskPassword prompts for the password with a masked input (--askpass).
	AskPassword bool
	// PassFile names a file holding the password (--pass-file).
	PassFile string
	// ServerAuthDir is the data directory given to --server-auth: the
	// password is looked up as a DistCache server in this environment would.
	ServerAuthDir string
	// PasswordOnCommandLine triggers redis-cli's warning (-a, --pass, -u).
	PasswordOnCommandLine bool
	// NoAuthWarning silences that warning.
	NoAuthWarning bool

	// DB is selected after connecting (-n or the URI path).
	DB int
	// Protocol is 2 or 3; 3 sends HELLO 3 after connecting.
	Protocol int
	// ClientName is sent with CLIENT SETNAME (--name, a DistCache addition).
	ClientName string

	// Output is the reply format; outputSet records an explicit choice.
	Output    OutputMode
	outputSet bool
	// BulkDelimiter (-d) and ReplyDelimiter (-D) apply to raw output.
	BulkDelimiter  string
	ReplyDelimiter string

	// Repeat runs the command this many times (-r); -1 means forever.
	Repeat int64
	// Interval waits between repetitions and tool cycles (-i).
	Interval time.Duration
	// StdinLastArg reads the last argument from stdin (-x).
	StdinLastArg bool
	// StdinTag replaces the argument equal to it with stdin (-X).
	StdinTag string
	// QuotedInput parses every argument with redis-cli's quoting rules.
	QuotedInput bool
	// ExitOnError makes an error reply exit with status 1 (-e).
	ExitOnError bool

	// Tool modes; at most one is used, in redis-cli's order of precedence.
	Pipe           bool
	PipeTimeout    time.Duration
	Scan           bool
	Pattern        string
	ScanCount      int
	BigKeys        bool
	MemKeys        bool
	MemKeysSamples int
	KeyStats       bool
	Cursor         uint64
	Top            int
	Latency        bool
	LatencyHistory bool
	LatencyDist    bool
	Stat           bool
	EvalFile       string
	// IntrinsicLatency is the test duration in seconds; zero disables it.
	IntrinsicLatency int
	// HotKeys (--hotkeys) samples key access frequency with OBJECT FREQ.
	HotKeys bool
	// LRUTest (--lru-test) simulates a cache workload over LRUTestKeys keys.
	LRUTest     bool
	LRUTestKeys int
	// Replica (--replica, --slave) prints the replication stream.
	Replica bool
	// RDBFile (--rdb) and FunctionsRDBFile (--functions-rdb) name the file
	// that receives the full-sync payload; "-" means standard output.
	RDBFile          string
	FunctionsRDBFile string
	// LDB (--ldb) debugs the --eval script; LDBSync (--ldb-sync-mode) keeps
	// the script's changes instead of rolling them back.
	LDB     bool
	LDBSync bool

	// Cluster (-c) follows -MOVED and -ASK redirections.
	Cluster bool
	// ClusterManager holds the --cluster subcommand and the --cluster-*
	// options; its Name is empty unless --cluster was given.
	ClusterManager ClusterManagerOptions
	// Verbose (--verbose) makes the cluster manager's rebalance print the
	// balance of every node.
	Verbose bool

	// TLS (--tls, or a rediss:// URI) wraps the connection in TLS.
	TLS bool
	// TLSSNI overrides the server name sent and verified (--sni).
	TLSSNI string
	// TLSCACert and TLSCACertDir name the trusted CA bundle and directory
	// (--cacert, --cacertdir); with neither the system roots are used.
	TLSCACert    string
	TLSCACertDir string
	// TLSInsecure skips certificate verification (--insecure).
	TLSInsecure bool
	// TLSCert and TLSKey are the client certificate and key (--cert, --key).
	TLSCert string
	TLSKey  string
	// TLSCiphers and TLSCipherSuites are the colon-separated cipher lists
	// (--tls-ciphers for TLS 1.2 and below, --tls-ciphersuites for 1.3).
	TLSCiphers      string
	TLSCipherSuites string

	// ShowHelp and ShowVersion print and exit.
	ShowHelp    bool
	ShowVersion bool

	// Command is the command to run; empty means interactive mode.
	Command []string
}

// UsageError is a command-line mistake; the caller prints it and exits 1.
type UsageError struct{ Msg string }

// Error returns the message.
func (e *UsageError) Error() string { return e.Msg }

// ClusterManagerOptions is a --cluster invocation: the cluster manager
// subcommand, its arguments and the --cluster-* options, with redis-cli's
// defaults.
type ClusterManagerOptions struct {
	// Name is the subcommand (create, check, ...); empty means no --cluster.
	Name string
	// Args are the words after the subcommand, up to the next option.
	Args []string
	// Replicas is --cluster-replicas, the replicas per master for create.
	Replicas int
	// MasterID is --cluster-master-id for add-node --cluster-slave.
	MasterID string
	// From and To are --cluster-from and --cluster-to for reshard.
	From, To string
	// Weights are the node=weight pairs of --cluster-weight.
	Weights []string
	// Slots is --cluster-slots, the number of slots reshard moves.
	Slots int
	// Timeout is --cluster-timeout in milliseconds, for MIGRATE and dials.
	Timeout int
	// Pipeline is --cluster-pipeline, the keys fetched and moved per MIGRATE.
	Pipeline int
	// Threshold is --cluster-threshold, rebalance's tolerance in percent.
	Threshold float64
	// Yes (--cluster-yes) answers yes to the confirmation prompts.
	Yes bool
	// Simulate (--cluster-simulate) makes rebalance only print its plan.
	Simulate bool
	// Replace (--cluster-replace) overwrites keys that exist on the target.
	Replace bool
	// Slave (--cluster-slave) adds the node as a replica.
	Slave bool
	// UseEmptyMasters (--cluster-use-empty-masters) lets rebalance give
	// slots to masters that have none.
	UseEmptyMasters bool
	// SearchMultipleOwners (--cluster-search-multiple-owners) makes check
	// and fix look for slots claimed by more than one master.
	SearchMultipleOwners bool
	// FixWithUnreachableMasters (--cluster-fix-with-unreachable-masters)
	// lets fix proceed while some masters cannot be reached.
	FixWithUnreachableMasters bool
	// OnlyMasters and OnlyReplicas restrict call to one role.
	OnlyMasters, OnlyReplicas bool
}

// clusterManagerDefaults are redis-cli's defaults for the --cluster-*
// options.
var clusterManagerDefaults = ClusterManagerOptions{Timeout: 60000, Pipeline: 10, Threshold: 2}

// ParseArgs parses args (without the program name) the way redis-cli does:
// options come first and the first word that is not an option starts the
// command. getenv supplies DISTCACHECLI_AUTH and REDISCLI_AUTH;
// stdoutIsTerminal picks the default output mode.
func ParseArgs(args []string, getenv func(string) string, stdoutIsTerminal bool) (*Options, error) {
	o := &Options{
		Host:           "127.0.0.1",
		Port:           7390,
		Network:        "tcp",
		Protocol:       2,
		BulkDelimiter:  "\n",
		ReplyDelimiter: "\n",
		Repeat:         1,
		PipeTimeout:    30 * time.Second,
		ScanCount:      10,
		Top:            10,
		Output:         OutputRaw,
		ClusterManager: clusterManagerDefaults,
	}
	if stdoutIsTerminal {
		o.Output = OutputStandard
	}
	protocolSet := false
	jsonSet := false
	var uri string

	i := 0
	// value returns the argument after the option at i, or false when the
	// option is the last word (redis-cli then reports a bad option).
	value := func() (string, bool) {
		if i+1 >= len(args) {
			return "", false
		}
		i++
		return args[i], true
	}
	bad := func(opt string) error {
		return &UsageError{fmt.Sprintf("Unrecognized option or bad number of args for: '%s'", opt)}
	}
	for ; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			break
		}
		var err error
		switch arg {
		case "--cluster":
			// The subcommand's arguments run up to the next option.
			if i+1 >= len(args) || o.ClusterManager.Name != "" {
				return nil, bad(arg)
			}
			i++
			o.ClusterManager.Name = args[i]
			j := i + 1
			for j < len(args) && !strings.HasPrefix(args[j], "-") {
				j++
			}
			o.ClusterManager.Args = append([]string(nil), args[i+1:j]...)
			i = j - 1
		case "--cluster-weight":
			if o.ClusterManager.Weights != nil {
				return nil, &UsageError{"WARNING: you cannot use --cluster-weight more than once.\n" +
					"You can set more weights by adding them as a space-separated list, ie:\n" +
					"--cluster-weight n1=w n2=w"}
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") && strings.Contains(args[i+1], "=") {
				i++
				o.ClusterManager.Weights = append(o.ClusterManager.Weights, args[i])
			}
		case "--cluster-replicas", "--cluster-master-id", "--cluster-from", "--cluster-to",
			"--cluster-slots", "--cluster-timeout", "--cluster-pipeline", "--cluster-threshold",
			"--cluster-from-user", "--cluster-from-pass":
			v, ok := value()
			if !ok {
				return nil, bad(arg)
			}
			err = o.ClusterManager.setValue(arg, v)
		case "--cluster-yes":
			o.ClusterManager.Yes = true
		case "--cluster-simulate":
			o.ClusterManager.Simulate = true
		case "--cluster-replace":
			o.ClusterManager.Replace = true
		case "--cluster-slave":
			o.ClusterManager.Slave = true
		case "--cluster-use-empty-masters":
			o.ClusterManager.UseEmptyMasters = true
		case "--cluster-search-multiple-owners":
			o.ClusterManager.SearchMultipleOwners = true
		case "--cluster-fix-with-unreachable-masters":
			o.ClusterManager.FixWithUnreachableMasters = true
		case "--cluster-only-masters":
			o.ClusterManager.OnlyMasters = true
		case "--cluster-only-replicas":
			o.ClusterManager.OnlyReplicas = true
		case "--cluster-from-askpass", "--cluster-copy":
			// Options of --cluster import, which distcache-cli does not
			// implement; accepted so that the subcommand's own error shows.
		case "-h", "-p", "-s", "-a", "--pass", "--user", "-u", "-n", "-r", "-i", "-t", "-d", "-D", "-X",
			"--name", "--pipe-timeout", "--pattern", "--quoted-pattern", "--count", "--memkeys-samples",
			"--keystats-samples", "--cursor", "--top", "--eval", "--intrinsic-latency", "--show-pushes",
			"--sni", "--cacert", "--cacertdir", "--cert", "--key", "--tls-ciphers", "--tls-ciphersuites",
			"--rdb", "--functions-rdb", "--lru-test", "--pass-file", "--server-auth":
			v, ok := value()
			if !ok {
				return nil, bad(arg)
			}
			err = o.setValue(arg, v, &uri)
		case "--help":
			o.ShowHelp = true
		case "-v", "--version":
			o.ShowVersion = true
		case "-2":
			o.Protocol, protocolSet = 2, true
		case "-3":
			o.Protocol, protocolSet = 3, true
		case "-4":
			o.Network = "tcp4"
		case "-6":
			o.Network = "tcp6"
		case "-x":
			o.StdinLastArg = true
		case "-e":
			o.ExitOnError = true
		case "--raw":
			o.Output, o.outputSet = OutputRaw, true
		case "--no-raw":
			o.Output, o.outputSet = OutputStandard, true
		case "--csv":
			o.Output, o.outputSet = OutputCSV, true
		case "--json":
			o.Output, o.outputSet, jsonSet = OutputJSON, true, true
		case "--quoted-json":
			o.Output, o.outputSet, jsonSet = OutputQuotedJSON, true, true
		case "--quoted-input":
			o.QuotedInput = true
		case "--askpass":
			o.AskPassword = true
		case "--no-auth-warning":
			o.NoAuthWarning = true
		case "--verbose":
			o.Verbose = true
		case "--pipe":
			o.Pipe = true
		case "--scan":
			o.Scan = true
		case "--bigkeys":
			o.BigKeys = true
		case "--memkeys":
			o.MemKeys = true
		case "--keystats":
			o.KeyStats = true
		case "--latency":
			o.Latency = true
		case "--latency-history":
			o.Latency, o.LatencyHistory = true, true
		case "--latency-dist":
			o.Latency, o.LatencyDist = true, true
		case "--stat":
			o.Stat = true
		case "-c":
			o.Cluster = true
		case "--tls":
			o.TLS = true
		case "--insecure":
			o.TLSInsecure = true
		case "--hotkeys":
			o.HotKeys = true
		case "--replica", "--slave":
			o.Replica = true
		case "--ldb":
			o.LDB = true
		case "--ldb-sync-mode":
			o.LDB, o.LDBSync = true, true
		default:
			return nil, bad(arg)
		}
		if err != nil {
			return nil, err
		}
	}
	o.Command = append([]string(nil), args[i:]...)

	// --json speaks RESP3 unless -2 was given, like redis-cli.
	if jsonSet && !protocolSet {
		o.Protocol = 3
	}
	if uri != "" {
		if err := o.applyURI(uri); err != nil {
			return nil, err
		}
	}
	// The password sources in order of precedence: -a/--pass/-u,
	// --pass-file, --server-auth, then the environment. --askpass replaces
	// them all at connect time.
	if err := o.readPasswordOptions(getenv); err != nil {
		return nil, err
	}
	if !o.HasPassword {
		for _, name := range []string{"DISTCACHECLI_AUTH", "REDISCLI_AUTH"} {
			if pw := getenv(name); pw != "" {
				o.Password, o.HasPassword = pw, true
				break
			}
		}
	}
	if o.QuotedInput {
		for j, a := range o.Command {
			parts, ok := resp.SplitArgs(a)
			if !ok || len(parts) != 1 {
				return nil, &UsageError{fmt.Sprintf("Invalid quoted string specified for --quoted-input: %s", a)}
			}
			o.Command[j] = parts[0]
		}
	}
	return o, nil
}

// setValue applies an option that takes a value.
func (o *Options) setValue(opt, v string, uri *string) error {
	var err error
	switch opt {
	case "-h":
		o.Host = v
	case "-p":
		o.Port, err = parsePort(v)
	case "-s":
		o.Socket = v
	case "-a", "--pass":
		o.Password, o.HasPassword, o.PasswordOnCommandLine = v, true, true
	case "--user":
		o.User = v
	case "--pass-file":
		o.PassFile = v
	case "--server-auth":
		o.ServerAuthDir = v
	case "-u":
		*uri = v
	case "-n":
		o.DB, err = strconv.Atoi(v)
	case "-r":
		o.Repeat, err = strconv.ParseInt(v, 10, 64)
	case "-i", "-t":
		var secs float64
		if secs, err = strconv.ParseFloat(v, 64); err == nil {
			d := time.Duration(secs * float64(time.Second))
			if opt == "-i" {
				o.Interval = d
			} else {
				o.ConnectTimeout = d
			}
		}
	case "-d":
		o.BulkDelimiter = v
	case "-D":
		o.ReplyDelimiter = v
	case "-X":
		o.StdinTag = v
	case "--name":
		o.ClientName = v
	case "--pipe-timeout":
		var secs int
		secs, err = strconv.Atoi(v)
		o.PipeTimeout = time.Duration(secs) * time.Second
	case "--pattern":
		o.Pattern = v
	case "--quoted-pattern":
		parts, ok := resp.SplitArgs(v)
		if !ok || len(parts) != 1 {
			return &UsageError{"Invalid quoted string specified for --quoted-pattern."}
		}
		o.Pattern = parts[0]
	case "--count":
		o.ScanCount, err = strconv.Atoi(v)
	case "--memkeys-samples", "--keystats-samples":
		o.MemKeysSamples, err = strconv.Atoi(v)
		if opt == "--memkeys-samples" {
			o.MemKeys = true
		} else {
			o.KeyStats = true
		}
	case "--cursor":
		o.Cursor, err = strconv.ParseUint(v, 10, 64)
	case "--top":
		o.Top, err = strconv.Atoi(v)
	case "--eval":
		o.EvalFile = v
	case "--intrinsic-latency":
		o.IntrinsicLatency, err = strconv.Atoi(v)
	case "--show-pushes":
		// Pushes are always shown; the option is accepted for scripts.
	case "--sni":
		o.TLSSNI = v
	case "--cacert":
		o.TLSCACert = v
	case "--cacertdir":
		o.TLSCACertDir = v
	case "--cert":
		o.TLSCert = v
	case "--key":
		o.TLSKey = v
	case "--tls-ciphers":
		o.TLSCiphers = v
	case "--tls-ciphersuites":
		o.TLSCipherSuites = v
	case "--rdb":
		o.RDBFile = v
	case "--functions-rdb":
		o.FunctionsRDBFile = v
	case "--lru-test":
		o.LRUTest = true
		o.LRUTestKeys, err = strconv.Atoi(v)
	}
	if err != nil {
		var ue *UsageError
		if errors.As(err, &ue) {
			return err
		}
		return &UsageError{fmt.Sprintf("Invalid value for '%s': %s", opt, v)}
	}
	return nil
}

// setValue applies a --cluster-* option that takes a value.
func (c *ClusterManagerOptions) setValue(opt, v string) error {
	var err error
	switch opt {
	case "--cluster-replicas":
		c.Replicas, err = strconv.Atoi(v)
	case "--cluster-master-id":
		c.MasterID = v
	case "--cluster-from":
		c.From = v
	case "--cluster-to":
		c.To = v
	case "--cluster-slots":
		c.Slots, err = strconv.Atoi(v)
	case "--cluster-timeout":
		c.Timeout, err = strconv.Atoi(v)
	case "--cluster-pipeline":
		c.Pipeline, err = strconv.Atoi(v)
	case "--cluster-threshold":
		c.Threshold, err = strconv.ParseFloat(v, 64)
	case "--cluster-from-user", "--cluster-from-pass":
		// --cluster import only; see the case in ParseArgs.
	}
	if err != nil {
		return &UsageError{fmt.Sprintf("Invalid value for '%s': %s", opt, v)}
	}
	return nil
}

// parsePort parses a TCP port number.
func parsePort(v string) (int, error) {
	p, err := strconv.Atoi(v)
	if err != nil || p < 0 || p > 65535 {
		return 0, &UsageError{fmt.Sprintf("Invalid server port: %s", v)}
	}
	return p, nil
}

// applyURI fills host, port, credentials and database from a
// redis://[[user]:password@]host[:port][/db] URI; distcache:// is accepted
// as a synonym. rediss:// turns TLS on.
func (o *Options) applyURI(raw string) error {
	scheme, rest, ok := strings.Cut(raw, "://")
	switch {
	case !ok:
		return &UsageError{"Invalid URI scheme"}
	case scheme == "rediss":
		o.TLS = true
	case scheme != "redis" && scheme != "distcache":
		return &UsageError{"Invalid URI scheme"}
	}
	u, err := url.Parse("redis://" + rest)
	if err != nil {
		return &UsageError{"Invalid URI: " + err.Error()}
	}
	if u.User != nil {
		if name := u.User.Username(); name != "" {
			o.User = name
		}
		if pw, set := u.User.Password(); set {
			o.Password, o.HasPassword, o.PasswordOnCommandLine = pw, true, true
		}
	}
	if h := u.Hostname(); h != "" {
		o.Host = h
	}
	if p := u.Port(); p != "" {
		if o.Port, err = parsePort(p); err != nil {
			return err
		}
	}
	if path := strings.TrimPrefix(u.Path, "/"); path != "" {
		if o.DB, err = strconv.Atoi(path); err != nil {
			return &UsageError{"Invalid URI: bad database number " + path}
		}
	}
	return nil
}

// Address returns the host:port (or socket path) the options point at, as
// shown in error messages and the prompt.
func (o *Options) Address() string {
	if o.Socket != "" {
		return o.Socket
	}
	return o.Host + ":" + strconv.Itoa(o.Port)
}
