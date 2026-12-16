<?php
// A short tour of common Redis features against a DistCache server using the
// Predis client. Prints "OK <step>" per check and exits non-zero on the first failure.

declare(strict_types=1);

require __DIR__ . '/vendor/autoload.php';

use Predis\Client;

$addr = getenv('DISTCACHE_ADDR') ?: 'localhost:7390';
[$host, $port] = explode(':', $addr, 2) + [1 => '7390'];
$params = ['scheme' => 'tcp', 'host' => $host, 'port' => (int) $port, 'read_write_timeout' => 5];
$password = getenv('DISTCACHE_PASSWORD');
if ($password !== false && $password !== '') {
    $params['password'] = $password;
}

$redis = new Client($params);

/** Runs one step: prints OK, or FAIL with the reason and exits 1. */
function check(string $step, callable $fn): void
{
    try {
        $fn();
    } catch (Throwable $e) {
        fwrite(STDERR, "FAIL $step: {$e->getMessage()}\n");
        exit(1);
    }
    echo "OK $step\n";
}

/** Throws unless $got equals $want (compared as strings, like the Go example). */
function expect(mixed $got, mixed $want): void
{
    $g = is_array($got) ? json_encode($got) : (string) $got;
    $w = is_array($want) ? json_encode($want) : (string) $want;
    if ($g !== $w) {
        throw new RuntimeException("got $g, want $w");
    }
}

check('ping', function () use ($redis) {
    $redis->ping();
    $info = $redis->info('server');
    // Predis returns INFO as ['Server' => [...]]; the key case differs by version.
    $server = $info['Server'] ?? $info['server'] ?? [];
    if (!isset($server['redis_version'])) {
        throw new RuntimeException('INFO server has no redis_version');
    }
});

$keys = ['ex:php:str', 'ex:php:hash', 'ex:php:list', 'ex:php:set', 'ex:php:zset', 'ex:php:counter'];
$redis->del($keys);

check('string+ttl', function () use ($redis) {
    $redis->set('ex:php:str', 'hello', 'EX', 10);
    expect($redis->get('ex:php:str'), 'hello');
    if ($redis->ttl('ex:php:str') <= 0) {
        throw new RuntimeException('missing TTL');
    }
});

check('data types', function () use ($redis) {
    $redis->hset('ex:php:hash', 'name', 'ann');
    $redis->hset('ex:php:hash', 'age', '30');
    $redis->rpush('ex:php:list', ['a', 'b', 'c']);
    $redis->sadd('ex:php:set', ['x', 'y', 'x']);
    $redis->zadd('ex:php:zset', ['bob' => 2, 'amy' => 1]);
    expect($redis->hget('ex:php:hash', 'name'), 'ann');
    expect($redis->lrange('ex:php:list', 0, -1), ['a', 'b', 'c']);
    expect($redis->scard('ex:php:set'), 2);
    expect($redis->zrange('ex:php:zset', 0, -1), ['amy', 'bob']);
});

check('pipeline', function () use ($redis) {
    // One round trip for all 100 commands.
    $redis->pipeline(function ($pipe) {
        for ($i = 0; $i < 100; $i++) {
            $pipe->incr('ex:php:counter');
        }
    });
    expect($redis->get('ex:php:counter'), 100);
});

check('multi/exec', function () use ($redis) {
    $res = $redis->transaction(function ($tx) {
        $tx->incr('ex:php:counter');
        $tx->incr('ex:php:counter');
    });
    expect($res[1], 102);
});

check('lua', function () use ($redis) {
    $v = $redis->eval("return redis.call('INCRBY', KEYS[1], ARGV[1])", 1, 'ex:php:counter', 8);
    expect($v, 110);
});

check('pubsub', function () use ($redis, $params) {
    // A subscribed connection can do nothing else, so the loop gets its own client.
    $sub = new Client($params);
    $loop = $sub->pubSubLoop();
    try {
        $loop->subscribe('ex:php:news');
        $loop->current(); // subscribe confirmation
        $redis->publish('ex:php:news', 'hi');
        $loop->next();
        $msg = $loop->current();
        if ($msg === false || $msg->kind !== 'message') {
            throw new RuntimeException('no message received');
        }
        expect($msg->payload, 'hi');
    } finally {
        $loop->stop();
    }
});

$redis->del($keys);
