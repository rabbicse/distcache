# Runs a short tour of common Redis features against a DistCache server using
# the redis-rb gem. Prints "OK <step>" per check and exits 1 on the first failure.
require "redis"

ADDR = ENV.fetch("DISTCACHE_ADDR", "")
ADDR = "localhost:7390" if ADDR.empty?
host, port = ADDR.split(":", 2)

KEYS = %w[ex:rb:str ex:rb:hash ex:rb:list ex:rb:set ex:rb:zset ex:rb:counter].freeze

password = ENV.fetch("DISTCACHE_PASSWORD", "")
password = nil if password.empty?

redis = Redis.new(host: host, port: Integer(port || 7390), password: password)

def expect(got, want)
  raise "got #{got.inspect}, want #{want.inspect}" unless got == want
end

# Runs one check, printing OK or exiting with FAIL.
def step(name, redis)
  yield
  puts "OK #{name}"
rescue StandardError => e
  warn "FAIL #{name}: #{e.message}"
  begin
    redis.del(*KEYS)
  rescue StandardError
    nil
  end
  exit 1
end

step("ping", redis) do
  expect(redis.ping, "PONG")
  warn "  redis_version #{redis.info("server")["redis_version"]}"
end

redis.del(*KEYS)

step("string+ttl", redis) do
  redis.set("ex:rb:str", "hello", ex: 10)
  expect(redis.get("ex:rb:str"), "hello")
  raise "missing TTL" unless redis.ttl("ex:rb:str").positive?
end

step("data types", redis) do
  redis.hset("ex:rb:hash", "name", "ann", "age", "30")
  redis.rpush("ex:rb:list", %w[a b c])
  redis.sadd("ex:rb:set", %w[x y x])
  redis.zadd("ex:rb:zset", [[2, "bob"], [1, "amy"]])
  expect(redis.hget("ex:rb:hash", "name"), "ann")
  expect(redis.lrange("ex:rb:list", 0, -1), %w[a b c])
  expect(redis.scard("ex:rb:set"), 2)
  expect(redis.zrange("ex:rb:zset", 0, -1), %w[amy bob])
end

step("pipeline", redis) do
  # All 100 commands are written to the socket before any reply is read.
  replies = redis.pipelined { |p| 100.times { p.incr("ex:rb:counter") } }
  expect(replies.length, 100)
  expect(redis.get("ex:rb:counter"), "100")
end

step("multi/exec", redis) do
  replies = redis.multi do |tx|
    tx.incr("ex:rb:counter")
    tx.incr("ex:rb:counter")
  end
  expect(replies[1], 102)
end

step("lua", redis) do
  v = redis.eval("return redis.call('INCRBY', KEYS[1], ARGV[1])", keys: ["ex:rb:counter"], argv: [8])
  expect(v, 110)
end

step("pubsub", redis) do
  # A subscribed connection can only run pub/sub commands, so it gets its own client
  # and thread. The queue hands the message back to the main thread.
  got = Queue.new
  ready = Queue.new
  sub_client = Redis.new(host: host, port: Integer(port || 7390), password: password)
  thread = Thread.new do
    sub_client.subscribe("ex:rb:news") do |on|
      on.subscribe { |_channel, _count| ready << true }
      on.message do |_channel, msg|
        got << msg
        sub_client.unsubscribe
      end
    end
  end
  raise "subscribe timed out" unless ready.pop(timeout: 5)

  redis.publish("ex:rb:news", "hi")
  msg = got.pop(timeout: 5)
  raise "no message within 5s" if msg.nil?

  expect(msg, "hi")
  thread.join(5)
  sub_client.close
end

redis.del(*KEYS)
redis.close
