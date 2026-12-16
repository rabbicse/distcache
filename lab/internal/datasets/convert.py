"""Convert an ann-benchmarks HDF5 dataset to fvecs/ivecs for distcache-lab.

Usage: convert.py <name> <url> <outdir>

Downloads url (http://, https:// or file://) to <outdir>/source.hdf5 while
hashing it with SHA-256, reads its train, test and neighbors datasets and
writes base.fvecs, query.fvecs, groundtruth.ivecs (int32) and manifest.json
into outdir, then deletes source.hdf5. The manifest is written last, so a
directory with a manifest is a complete conversion.

Progress goes to stdout as JSON lines:
{"type":"progress","phase":"download|convert","done":..,"total":..}
Download progress counts bytes (total 0 when the size is unknown); convert
progress counts rows over the three datasets.

It runs inside a throwaway python:3.12-slim container with h5py and numpy;
the lab itself stays stdlib-only Go. The lab embeds this file as
datasets.ConvertScript.
"""

import hashlib
import json
import os
import sys
import time
import urllib.request

import h5py
import numpy as np

CHUNK_BYTES = 1 << 20
CHUNK_ROWS = 50000


def progress(phase, done, total):
    print(json.dumps({"type": "progress", "phase": phase, "done": done, "total": total}), flush=True)


def download(url, path):
    """Streams url to path and returns its SHA-256 as hex."""
    h = hashlib.sha256()
    with urllib.request.urlopen(url) as resp, open(path, "wb") as out:
        total = int(resp.headers.get("Content-Length") or 0)
        done = 0
        last = 0.0
        progress("download", 0, total)
        while True:
            buf = resp.read(CHUNK_BYTES)
            if not buf:
                break
            out.write(buf)
            h.update(buf)
            done += len(buf)
            now = time.monotonic()
            if now - last >= 1:
                progress("download", done, total)
                last = now
        progress("download", done, total)
    return h.hexdigest()


def write_vecs(ds, path, dtype, step):
    """Writes the 2-D dataset ds to path as fvecs (float32) or ivecs (int32):
    each row prefixed by its dimension as a little-endian int32. step(rows)
    is called after each chunk."""
    rows, dim = ds.shape
    tmp = path + ".tmp"
    with open(tmp, "wb") as out:
        for start in range(0, rows, CHUNK_ROWS):
            chunk = np.asarray(ds[start:start + CHUNK_ROWS])
            rec = np.empty((chunk.shape[0], dim + 1), dtype=dtype)
            rec.view("<i4")[:, 0] = dim
            rec[:, 1:] = chunk.astype(dtype)
            rec.tofile(out)
            step(chunk.shape[0])
    os.replace(tmp, path)
    os.chmod(path, 0o644)


def main(argv):
    if len(argv) != 4:
        print("usage: convert.py <name> <url> <outdir>", file=sys.stderr)
        return 2
    name, url, outdir = argv[1], argv[2], argv[3]
    os.makedirs(outdir, mode=0o755, exist_ok=True)
    os.chmod(outdir, 0o755)
    source = os.path.join(outdir, "source.hdf5")

    sha = download(url, source)

    with h5py.File(source, "r") as f:
        train, test, neighbors = f["train"], f["test"], f["neighbors"]
        if train.shape[1] != test.shape[1]:
            print("train has %d dimensions, test %d" % (train.shape[1], test.shape[1]), file=sys.stderr)
            return 1
        total = train.shape[0] + test.shape[0] + neighbors.shape[0]
        state = {"done": 0, "last": 0.0}

        def step(rows):
            state["done"] += rows
            now = time.monotonic()
            if now - state["last"] >= 1 or state["done"] == total:
                progress("convert", state["done"], total)
                state["last"] = now

        progress("convert", 0, total)
        write_vecs(train, os.path.join(outdir, "base.fvecs"), "<f4", step)
        write_vecs(test, os.path.join(outdir, "query.fvecs"), "<f4", step)
        write_vecs(neighbors, os.path.join(outdir, "groundtruth.ivecs"), "<i4", step)
        manifest = {
            "name": name,
            "source_url": url,
            "source_sha256": sha,
            "dims": int(train.shape[1]),
            "base": int(train.shape[0]),
            "queries": int(test.shape[0]),
            "truth": [],
        }

    os.remove(source)
    path = os.path.join(outdir, "manifest.json")
    with open(path + ".tmp", "w") as out:
        json.dump(manifest, out, indent=2)
        out.write("\n")
    os.replace(path + ".tmp", path)
    os.chmod(path, 0o644)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
