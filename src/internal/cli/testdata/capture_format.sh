#!/bin/bash
# Reply-format golden capture: for every case, the raw RESP2 and RESP3 reply
# bytes (read straight off a socket) and redis-cli's stdout/stderr in each
# output mode. Everything is base64 so bytes survive exactly.
P=7499
redis-server --port $P --save "" --daemonize yes >/dev/null; sleep 0.5
c() { redis-cli -p $P "$@"; }

cat > /tmp/raw.pl <<'PERL'
use IO::Socket::INET; binmode STDOUT;
my ($proto, @args) = @ARGV;
my $s = IO::Socket::INET->new(PeerAddr=>"127.0.0.1:7499") or die;
sub rd { my $buf=""; my $r; $s->blocking(0); select(undef,undef,undef,0.15);
  while (1) { my $n = sysread($s, my $chunk, 65536); last unless $n; $buf.=$chunk; select(undef,undef,undef,0.02);} $s->blocking(1); return $buf; }
sub cmd { my $o = "*".scalar(@_)."\r\n"; $o .= "\$".length($_)."\r\n$_\r\n" for @_; print $s $o; }
if ($proto == 3) { cmd("HELLO","3"); rd(); }
cmd(@args); print rd();
PERL

# Data set.
c set str hello >/dev/null
c set empty "" >/dev/null
c set esc $'a"b\\c\n\r\t\a\b\x01\x7f\xc3\xa9 z' >/dev/null
c set num 42 >/dev/null
c rpush list a b c >/dev/null
c rpush big 1 2 3 4 5 6 7 8 9 10 11 12 >/dev/null
c hset h f1 v1 >/dev/null
c sadd s m1 >/dev/null
c zadd z 1 a 2.5 b inf c >/dev/null
c xadd st 1-1 f v x y >/dev/null

emit() {
  local name="$1"; shift
  echo "### $name"
  printf 'cmd:'; printf ' %q' "$@"; echo
  echo "resp2: $(perl /tmp/raw.pl 2 "$@" | base64 -w0)"
  echo "resp3: $(perl /tmp/raw.pl 3 "$@" | base64 -w0)"
  for mode in "-2 --no-raw" "-3 --no-raw" "-2 --raw" "-3 --raw" "-2 --csv" "-3 --csv" "-2 --json" "-3 --json" "-2 --quoted-json" "-3 --quoted-json"; do
    c $mode "$@" >/tmp/o 2>/tmp/e; rc=$?
    echo "out $mode: $(base64 -w0 </tmp/o)"
    echo "err $mode: $(base64 -w0 </tmp/e)"
    echo "rc $mode: $rc"
  done
}

emit ping ping
emit status-set set k v
emit get get str
emit get-empty get empty
emit get-escape get esc
emit get-nil get missing
emit int strlen str
emit int-neg eval "return -7" 0
emit array lrange list 0 -1
emit array-empty lrange missing 0 -1
emit array-12 lrange big 0 -1
emit hash hgetall h
emit hash-empty hgetall missing
emit set smembers s
emit set-empty smembers missing
emit zrange-scores zrange z 0 -1 withscores
emit double zscore z b
emit double-inf zscore z c
emit stream xrange st - +
emit xread xread streams st 0
emit mget-nil mget str missing
emit config-map config get maxmemory
emit err-unknown foo bar
emit err-wrongtype lpush str x
emit lua-nested eval "return {1,'a',{2,{'x','y'}},false,{},{err='E1 bad thing'},{ok='fine'},''}" 0
emit lua-nested-12 eval "local t={} for i=1,11 do t[i]={i,{'a','b'}} end return t" 0
emit lua-empty-nested eval "return {{}, {{}}}" 0
emit lua-double eval "redis.setresp(3); return {double=3.14}" 0
emit lua-true eval "redis.setresp(3); return true" 0
emit lua-false eval "redis.setresp(3); return false" 0
emit lua-bignum eval "redis.setresp(3); return {big_number='1234567890123456789012345678901234567890'}" 0
emit lua-verbatim eval "redis.setresp(3); return {verbatim_string={format='txt', string='hello\nworld'}}" 0
emit lua-map eval "redis.setresp(3); return {map={k={1,'two',{map={z='q'}}}}}" 0
emit lua-set eval "redis.setresp(3); return {set={a=true}}" 0
emit lua-nul eval "return 'a\0b'" 0
emit lua-nil-in-array eval "redis.setresp(3); return {1, redis.call('get','missing'), 3}" 0
emit lua-arr-of-maps eval "redis.setresp(3); return {{map={a=1}},{map={b={1,2}}}}" 0
emit lua-double-neg eval "redis.setresp(3); return {double=-0.5}" 0
emit lua-unicode eval "return {'\226\130\172', 'tab\there', 'back\\\\slash'}" 0
emit status-in-array eval "return {{ok='OK'},{ok='QUEUED'}}" 0
emit hello-like eval "redis.setresp(3); return {map={server='redis', proto=3}}" 0
echo "### end"
