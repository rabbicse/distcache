# Python: the protobuf port with the protobuf package

Typed requests with a module generated from `proto/distcache.proto`. `main.py`
generates `distcache_pb2.py` on first run with the `protoc` bundled in
grpcio-tools, so there is no separate step. The protobuf package has no
length-prefix helpers, so `main.py` writes and reads the varint itself.

## Run

Start a server with `--protobuf-port 6390` (see [../README.md](../README.md)), then:

```sh
cd examples/protobuf/python
python3 -m venv .venv
.venv/bin/pip install -r requirements.txt
.venv/bin/python main.py
```

With Docker, from the repository root (the server on the same host). The whole
repository is mounted because the schema is outside this folder:

```sh
docker run --rm --network host -v "$PWD":/src -w /src/examples/protobuf/python python:3.13 \
  sh -c 'pip install -q -r requirements.txt && python main.py'
```

To generate the module yourself instead, with any `protoc`:

```sh
protoc -I ../../../proto --python_out=. distcache.proto
```

## Set and get

```python
sock.sendall(frame(pb.Request(set=pb.Set(key=b"k", value=b"v", ttl_ms=60_000))))
reply = read_reply(f)  # f = sock.makefile("rb")
```

The delete operation is the field `delete` (`del` is a Python keyword):
`pb.Request(delete=pb.Del(keys=[b"a", b"b"]))`.
