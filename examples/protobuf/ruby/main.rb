# Talks to DistCache's protobuf port with typed requests.
#
# Set with a time to live, Get, Ttl, Incr, MGet and Delete, then one command
# sent as args. Connects to 127.0.0.1:6390, or to DISTCACHE_PB_ADDR
# (host:port), and sends AUTH first when DISTCACHE_PASSWORD is set. On first run it generates distcache_pb.rb from
# proto/distcache.proto with the protoc of the grpc-tools gem.
require "rbconfig"
require "socket"

HERE = __dir__
PROTO_DIR = File.expand_path("../../../proto", HERE)

# Generates distcache_pb.rb beside this file if it is missing or older than the schema.
def generate
  proto = File.join(PROTO_DIR, "distcache.proto")
  out = File.join(HERE, "distcache_pb.rb")
  return if File.exist?(out) && File.mtime(out) >= File.mtime(proto)

  protoc = Gem.bin_path("grpc-tools", "grpc_tools_ruby_protoc")
  ok = system(RbConfig.ruby, protoc, "-I#{PROTO_DIR}", "--ruby_out=#{HERE}", proto)
  abort "protoc failed" unless ok
end

generate
require "google/protobuf"
require_relative "distcache_pb"

# The messages live in Distcache::V1. Distcache::V1::Set is not Ruby's ::Set.
PB = Distcache::V1

# Encodes value as a protobuf varint.
def write_varint(value)
  out = "".b
  while value >= 0x80
    out << ((value & 0x7F) | 0x80)
    value >>= 7
  end
  out << value
end

def read_exact(io, n)
  data = io.read(n)
  raise "connection closed" if data.nil? || data.bytesize != n

  data
end

def read_varint(io)
  shift = value = 0
  loop do
    b = read_exact(io, 1).getbyte(0)
    value |= (b & 0x7F) << shift
    return value if b < 0x80

    shift += 7
  end
end

# Serializes message with its length in front, as the port expects.
def frame(message)
  data = PB::Request.encode(message)
  write_varint(data.bytesize) + data
end

# Reads one length-prefixed Reply from io.
def read_reply(io)
  PB::Reply.decode(read_exact(io, read_varint(io)))
end

# Renders a reply for printing.
def show(r)
  case r.value
  when :simple_string then r.simple_string.dup.force_encoding("UTF-8")
  when :bulk_string then r.bulk_string.dup.force_encoding("UTF-8").inspect
  when :integer then r.integer.to_s
  when :null then "(nil)"
  when :array then "[" + r.array.items.map { |i| show(i) }.join(", ") + "]"
  else r.to_s
  end
end

# Sends one length-prefixed Request at a time and reads its Reply.
class Client
  def initialize(addr)
    host, port = addr.rpartition(":").then { |h, _, p| [h, p] }
    @sock = TCPSocket.new(host, Integer(port))
    @sock.binmode
  end

  # Sends AUTH with password and aborts if the server refuses it.
  def authenticate(password)
    @sock.write(frame(PB::Request.new(args: ["AUTH".b, password.b])))
    reply = read_reply(@sock)
    abort "AUTH failed: #{reply.error.dup.force_encoding("UTF-8")}" if reply.value == :error
  end

  def call(name, request)
    @sock.write(frame(request))
    reply = read_reply(@sock)
    abort "#{name}: #{reply.error.dup.force_encoding("UTF-8")}" if reply.value == :error
    puts format("%-30s %s", name, show(reply))
    reply
  end
end

addr = ENV.fetch("DISTCACHE_PB_ADDR", "")
addr = "127.0.0.1:6390" if addr.empty?
c = Client.new(addr)
password = ENV.fetch("DISTCACHE_PASSWORD", "")
c.authenticate(password) unless password.empty?
c.call("Set greeting (60 s)",
       PB::Request.new(set: PB::Set.new(key: "greeting".b, value: "hello".b, ttl_ms: 60_000)))
c.call("Get greeting", PB::Request.new(get: PB::Get.new(key: "greeting".b)))
c.call("Ttl greeting", PB::Request.new(ttl: PB::Ttl.new(key: "greeting".b)))
c.call("Incr visits", PB::Request.new(incr: PB::Incr.new(key: "visits".b)))
c.call("MGet greeting visits missing",
       PB::Request.new(mget: PB::MGet.new(keys: ["greeting".b, "visits".b, "missing".b])))
c.call("Delete greeting visits",
       PB::Request.new(delete: PB::Del.new(keys: ["greeting".b, "visits".b])))
# Any other command goes in args.
c.call("args: PING", PB::Request.new(args: ["PING".b]))
