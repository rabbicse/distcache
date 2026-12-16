<?php
// Talk to DistCache's protobuf port with typed requests.
//
// Set with a time to live, Get, Ttl, Incr, MGet and Delete, then one command
// sent as args. Connects to 127.0.0.1:6390, or to DISTCACHE_PB_ADDR
// (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set. On first run it generates the classes in gen/ from
// proto/distcache.proto with protoc, which must be on the PATH.

declare(strict_types=1);

require __DIR__ . '/vendor/autoload.php';

const PROTO_DIR = __DIR__ . '/../../../proto';
const GEN_DIR = __DIR__ . '/gen';

/** Generates the PHP classes into gen/ if they are missing or older than the schema. */
function generate(): void
{
    $proto = PROTO_DIR . '/distcache.proto';
    $marker = GEN_DIR . '/GPBMetadata/Distcache.php';
    if (is_file($marker) && filemtime($marker) >= filemtime($proto)) {
        return;
    }
    if (!is_dir(GEN_DIR) && !mkdir(GEN_DIR, 0777, true)) {
        fwrite(STDERR, "cannot create " . GEN_DIR . "\n");
        exit(1);
    }
    $cmd = 'protoc -I ' . escapeshellarg(PROTO_DIR) . ' --php_out=' . escapeshellarg(GEN_DIR)
        . ' ' . escapeshellarg($proto) . ' 2>&1';
    exec($cmd, $out, $status);
    if ($status !== 0) {
        fwrite(STDERR, "protoc failed (is protoc installed?):\n" . implode("\n", $out) . "\n");
        exit(1);
    }
}

generate();

// The generated classes (package distcache.v1) are not known to Composer: load them from gen/.
spl_autoload_register(function (string $class): void {
    foreach (['Distcache\\V1\\', 'GPBMetadata\\'] as $prefix) {
        if (str_starts_with($class, $prefix)) {
            $file = GEN_DIR . '/' . str_replace('\\', '/', $class) . '.php';
            if (is_file($file)) {
                require $file;
            }
        }
    }
});

use Distcache\V1\Del;
use Distcache\V1\Get;
use Distcache\V1\Incr;
use Distcache\V1\MGet;
use Distcache\V1\Reply;
use Distcache\V1\Request;
use Distcache\V1\Set;
use Distcache\V1\Ttl;

/** Encodes $value as a protobuf varint. */
function writeVarint(int $value): string
{
    $out = '';
    while ($value >= 0x80) {
        $out .= chr($value & 0x7F | 0x80);
        $value >>= 7;
    }
    return $out . chr($value);
}

/** Reads exactly $n bytes from $sock. */
function readExact($sock, int $n): string
{
    $data = '';
    while (strlen($data) < $n) {
        $chunk = fread($sock, $n - strlen($data));
        if ($chunk === false || $chunk === '') {
            throw new RuntimeException('connection closed');
        }
        $data .= $chunk;
    }
    return $data;
}

/** Reads a varint from $sock. */
function readVarint($sock): int
{
    $shift = 0;
    $value = 0;
    while (true) {
        $b = ord(readExact($sock, 1));
        $value |= ($b & 0x7F) << $shift;
        if ($b < 0x80) {
            return $value;
        }
        $shift += 7;
    }
}

/** Serializes $message with its length in front, as the port expects. */
function frame(Request $message): string
{
    $data = $message->serializeToString();
    return writeVarint(strlen($data)) . $data;
}

/** Reads one length-prefixed Reply from $sock. */
function readReply($sock): Reply
{
    $reply = new Reply();
    $reply->mergeFromString(readExact($sock, readVarint($sock)));
    return $reply;
}

/** Renders a reply for printing. */
function show(Reply $r): string
{
    switch ($r->getValue()) {
        case 'simple_string':
            return $r->getSimpleString();
        case 'bulk_string':
            return '"' . $r->getBulkString() . '"';
        case 'integer':
            return (string) $r->getInteger();
        case 'null':
            return '(nil)';
        case 'array':
            $items = [];
            foreach ($r->getArray()->getItems() as $item) {
                $items[] = show($item);
            }
            return '[' . implode(', ', $items) . ']';
        default:
            return $r->serializeToJsonString();
    }
}

/** Sends one length-prefixed Request at a time and reads its Reply. */
final class Client
{
    /** @var resource */
    private $sock;

    public function __construct(string $addr)
    {
        $sock = @stream_socket_client('tcp://' . $addr, $errno, $errstr, 5);
        if ($sock === false) {
            fwrite(STDERR, "connect $addr: $errstr\n");
            exit(1);
        }
        stream_set_timeout($sock, 5);
        $this->sock = $sock;
    }

    /** Sends AUTH with $password and exits if the server refuses it. */
    public function authenticate(string $password): void
    {
        fwrite($this->sock, frame((new Request())->setArgs(['AUTH', $password])));
        $reply = readReply($this->sock);
        if ($reply->getValue() === 'error') {
            fwrite(STDERR, "AUTH failed: {$reply->getError()}\n");
            exit(1);
        }
    }

    public function call(string $name, Request $request): Reply
    {
        fwrite($this->sock, frame($request));
        $reply = readReply($this->sock);
        if ($reply->getValue() === 'error') {
            fwrite(STDERR, "$name: {$reply->getError()}\n");
            exit(1);
        }
        printf("%-30s %s\n", $name, show($reply));
        return $reply;
    }
}

$c = new Client(getenv('DISTCACHE_PB_ADDR') ?: '127.0.0.1:6390');
$password = getenv('DISTCACHE_PASSWORD');
if ($password !== false && $password !== '') {
    $c->authenticate($password);
}

$c->call('Set greeting (60 s)', (new Request())->setSet(
    (new Set())->setKey('greeting')->setValue('hello')->setTtlMs(60000)));
$c->call('Get greeting', (new Request())->setGet((new Get())->setKey('greeting')));
$c->call('Ttl greeting', (new Request())->setTtl((new Ttl())->setKey('greeting')));
$c->call('Incr visits', (new Request())->setIncr((new Incr())->setKey('visits')));
$c->call('MGet greeting visits missing', (new Request())->setMget(
    (new MGet())->setKeys(['greeting', 'visits', 'missing'])));
$c->call('Delete greeting visits', (new Request())->setDelete(
    (new Del())->setKeys(['greeting', 'visits'])));
// Any other command goes in args.
$c->call('args: PING', (new Request())->setArgs(['PING']));
