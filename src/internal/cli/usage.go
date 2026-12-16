// The --help text.

package cli

import (
	"fmt"
	"io"
)

// usageText lists the supported options, grouped like redis-cli's help.
const usageText = `Usage: distcache-cli [OPTIONS] [cmd [arg [arg ...]]]
  -h <hostname>      Server hostname (default: 127.0.0.1).
  -p <port>          Server port (default: 7390).
  -s <socket>        Server Unix socket (overrides hostname and port).
  -t <timeout>       Connection timeout in seconds, decimals allowed
                     (default: 0, no limit).
  -a <password>      Password to authenticate with. The DISTCACHECLI_AUTH
                     environment variable (or REDISCLI_AUTH) is a safer way
                     to pass it; this option wins if both are given.
  --user <username>  Username for ACL-style 'AUTH username password'.
  --pass <password>  Same as -a.
  --askpass          Read the password from STDIN with the input masked;
                     -a and the environment variables are then ignored.
  --pass-file <file> Read the password from <file> (one line). Like the
                     server's secret files, it must not be readable or
                     writable by others. -a wins if both are given.
  --server-auth <dir> Use the password a DistCache server in this
                     environment uses: DISTCACHE_PASSWORD, the file in
                     DISTCACHE_PASSWORD_FILE, /run/secrets/distcache_password
                     or the generated <dir>/distcache.password, the first
                     that exists. For health checks next to the server.
  -u <uri>           Server URI: redis://user:password@host:port/dbnum
                     (distcache:// is accepted too). User, password and
                     dbnum are optional.
  -n <db>            Database number.
  -c                 Enable cluster mode: follow -MOVED and -ASK redirections
                     (up to 16 per command).
  --tls              Establish a secure TLS connection (also -u rediss://...).
  --sni <host>       Server name for the TLS handshake (default: the host).
  --cacert <file>    CA certificate file to verify the server with.
  --cacertdir <dir>  Directory holding trusted CA certificate files.
  --insecure         Do not verify the server certificate (--tls only).
  --cert <file>      Client certificate to authenticate with.
  --key <file>       Private key for --cert (default: the --cert file).
  --tls-ciphers <list>  Colon-separated TLS 1.2 ciphers (OpenSSL names).
  --tls-ciphersuites <list>  Checked, but TLS 1.3 suites cannot be
                     restricted by this client.
  -2                 Use the RESP2 protocol (the default).
  -3                 Use the RESP3 protocol (sends HELLO 3).
  -4                 Prefer IPv4 when resolving the hostname.
  -6                 Prefer IPv6 when resolving the hostname.
  --name <name>      Set the connection name with CLIENT SETNAME.
  -r <repeat>        Run the command N times (-1 runs it forever).
  -i <interval>      Wait <interval> seconds between repeats, decimals
                     allowed (-i 0.1). Also the pause per cycle of --scan
                     and --stat, and per 100 keys of --bigkeys, --memkeys
                     and --keystats.
  -x                 Read the last argument from STDIN.
  -X <tag>           Read the argument equal to <tag> from STDIN.
  -d <delimiter>     Delimiter between the elements of an aggregate reply
                     in raw output (default: \n).
  -D <delimiter>     Delimiter after each reply in raw output (default: \n).
  -e                 Exit with status 1 when the command returns an error.
  --raw              Raw output (the default when STDOUT is not a tty).
  --no-raw           Formatted output even when STDOUT is not a tty.
  --quoted-input     Parse every argument as a quoted string.
  --csv              CSV output.
  --json             JSON output (switches to RESP3 unless -2 is given).
  --quoted-json      Like --json, with ASCII-only quoted strings.
  --show-pushes <yn> Accepted for compatibility; pushes are always shown.
  --stat             Print rolling server stats: keys, memory, clients, ...
  --latency          Sample the server's latency continuously. When STDOUT
                     is not a tty, or with --raw or --csv, sample for one
                     second (or -i) and print a single result.
  --latency-history  Like --latency, starting a new line every 15 seconds
                     (change with -i).
  --latency-dist     Show latency as a spectrum (needs xterm 256 colours).
                     The interval is 1 second (change with -i).
  --pipe             Send raw RESP read from STDIN to the server.
  --pipe-timeout <n> In --pipe mode, give up when no reply arrives for <n>
                     seconds after all data was sent (default: 30, 0 waits
                     forever).
  --bigkeys          Find the keys with the most elements per type.
  --memkeys          Find the keys using the most memory per type.
  --memkeys-samples <n> Like --memkeys, sampling <n> elements per key.
  --keystats         Key size and length statistics (--bigkeys and
                     --memkeys combined).
  --keystats-samples <n> Like --keystats, sampling <n> elements per key.
  --cursor <n>       Start --keystats at SCAN cursor <n>.
  --top <n>          Show the <n> largest keys in --keystats (default: 10).
  --hotkeys          Find the most frequently accessed keys with OBJECT FREQ
                     (needs maxmemory-policy allkeys-lfu or volatile-lfu).
  --lru-test <keys>  Simulate a cache workload over <keys> keys and print the
                     hit rate every second.
  --replica          Act as a replica and print the commands the server
                     propagates, as CSV (also --slave).
  --rdb <file>       Save the server's full-sync payload to <file> ("-" for
                     STDOUT). This is DistCache's DCSNAP snapshot, not an
                     RDB file: Redis cannot load it.
  --functions-rdb <file>  Like --rdb; DistCache cannot send only the
                     functions, so the payload is the whole dataset.
  --ldb              Debug the --eval script with the Lua debugger.
  --ldb-sync-mode    Like --ldb, keeping the script's changes (SCRIPT DEBUG
                     SYNC) instead of rolling them back.
  --scan             List all keys with SCAN.
  --pattern <pat>    Key pattern for --scan, --bigkeys, --memkeys and
                     --keystats (default: *).
  --quoted-pattern <pat> Like --pattern, parsed as a quoted string so it
                     can hold any byte.
  --count <count>    COUNT hint for those SCANs (default: 10).
  --intrinsic-latency <sec> Measure this machine's own latency for <sec>
                     seconds (no server involved).
  --eval <file>      Run the Lua script in <file> with EVAL.
  --cluster <command> [args...] [opts...]
                     Cluster Manager command and arguments (see below).
  --no-auth-warning  Do not warn about a password on the command line.
  --verbose          Verbose mode (rebalance prints every node's balance).
  --help             Print this help and exit.
  --version          Print the version and exit.

Cluster Manager Commands:
  Use --cluster help to list all available cluster manager commands.

Examples:
  distcache-cli -u redis://default:PASSWORD@localhost:7390/0
  cat /etc/passwd | distcache-cli -x set mypasswd
  distcache-cli -r 100 lpush mylist x
  distcache-cli -r 100 -i 1 info | grep used_memory_human:
  distcache-cli --quoted-input set '"null-\x00-separated"' value
  distcache-cli --eval myscript.lua key1 key2 , arg1 arg2 arg3
  distcache-cli --scan --pattern '*:12345*'
  distcache-cli --scan --pattern '*:12345*' --count 100

  (With --eval, the comma separates KEYS[] from ARGV[].)

Without a command, distcache-cli starts in interactive mode; type "help"
there for help on commands.
`

// writeUsage prints the version line and usageText.
func writeUsage(w io.Writer) {
	_, _ = fmt.Fprintf(w, "distcache-cli %s\n\n%s", Version, usageText)
}
