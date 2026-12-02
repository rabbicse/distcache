#!/bin/bash
# Help-text golden capture: the raw RESP2 reply of COMMAND DOCS for some
# commands and redis-cli's "help <command>" output for the same commands
# (interactive mode reading from a pipe, so no prompt is printed).
P=7499
redis-server --port $P --save "" --daemonize yes >/dev/null; sleep 0.5
cat > /tmp/raw.pl <<'PERL'
use IO::Socket::INET; binmode STDOUT;
my @args = @ARGV;
my $s = IO::Socket::INET->new(PeerAddr=>"127.0.0.1:7499") or die;
sub rd { my $buf=""; $s->blocking(0); select(undef,undef,undef,0.3);
  while (1) { my $n = sysread($s, my $chunk, 65536); last unless $n; $buf.=$chunk; select(undef,undef,undef,0.05);} $s->blocking(1); return $buf; }
sub cmd { my $o = "*".scalar(@_)."\r\n"; $o .= "\$".length($_)."\r\n$_\r\n" for @_; print $s $o; }
cmd(@args); print rd();
PERL
emit() {
  local name="$1"; shift
  echo "### $name"
  echo "docs: $(perl /tmp/raw.pl COMMAND DOCS "$@" | base64 -w0)"
  printf 'help %s\n' "$name" | redis-cli -p $P >/tmp/o 2>/tmp/e
  echo "out: $(base64 -w0 </tmp/o)"
  echo "err: $(base64 -w0 </tmp/e)"
}
emit set set
emit get get
emit select select
emit lrange lrange
emit blpop blpop
emit auth auth
emit subscribe subscribe
emit echo echo
emit hgetall hgetall
emit xread xread
emit zadd zadd
emit sort sort
emit "config get" config
emit "client kill" client
emit "@hyperloglog" pfadd pfcount pfdebug pfmerge pfselftest
echo "### end"
