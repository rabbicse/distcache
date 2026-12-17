#!/bin/sh
# Entrypoint of the GPU image: starts distcache-gpu when the container can see
# an NVIDIA GPU, then replaces itself with distcache-server. Without a GPU only
# the server runs. The helper's socket is /data/distcache-gpu.sock, which is
# where the server (dir /data) looks for it, so no extra setting is needed.
# The server finds the helper by retrying every few seconds, so the two may
# start in either order, and a helper that exits later only leaves the server
# on the CPU.
if nvidia-smi -L >/dev/null 2>&1; then
	distcache-gpu --socket /data/distcache-gpu.sock &
else
	echo "gpu-entrypoint: no NVIDIA GPU visible, starting the server without distcache-gpu" >&2
fi
exec distcache-server "$@"
