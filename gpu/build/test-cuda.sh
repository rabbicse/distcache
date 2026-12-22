#!/usr/bin/env bash
# test-cuda.sh builds the CUDA dev image and runs, in a container with the
# GPU, the kernel build, `go vet -tags cuda`, the cuda-tagged backend tests,
# the helper tests on the CUDA backend (HELPER_BACKEND=cuda) and the search
# benchmark. Run it from the gpu/ directory on a Linux host with Docker and
# the NVIDIA CDI device. The repository is mounted read-only and copied
# inside, so the host tree gets no build output.
#
#   GLOVE_DIR=~/distcache-ci/vb3-c3f0813/data build/test-cuda.sh
#
# Environment: GLOVE_DIR (mounted read-only for TestCUDAGlove; skipped when
# unset), GLOVE_TRAIN / GLOVE_TEST (file names in it), RUN (a -run regex for
# the backend tests), BENCH=0 (skip the benchmark).
set -euo pipefail

gpu_dir=$(cd "$(dirname "$0")/.." && pwd)
repo=$(cd "$gpu_dir/.." && pwd)
image=distcache-gpu-dev

ctx=$(mktemp -d)
trap 'rmdir "$ctx"' EXIT
docker build -f "$gpu_dir/build/Dockerfile.dev" -t "$image" "$ctx"

args=(--rm --name "distcache-gpu-test-$$" --device nvidia.com/gpu=all
	-v "$repo:/repo:ro"
	-e "RUN=${RUN:-.}" -e "BENCH=${BENCH:-1}")
if [ -n "${GLOVE_DIR:-}" ]; then
	args+=(-v "$GLOVE_DIR:/data/glove:ro" -e GLOVE_DIR=/data/glove)
	if [ -n "${GLOVE_TRAIN:-}" ]; then args+=(-e "GLOVE_TRAIN=$GLOVE_TRAIN"); fi
	if [ -n "${GLOVE_TEST:-}" ]; then args+=(-e "GLOVE_TEST=$GLOVE_TEST"); fi
fi

docker run "${args[@]}" "$image" bash -c '
set -euo pipefail
mkdir -p /work
cp /repo/go.mod /work/
if [ -f /repo/go.sum ]; then cp /repo/go.sum /work/; fi
cp -r /repo/src /repo/gpu /work/
cd /work/gpu
rm -f internal/backend/libdckernels.a internal/backend/kernels.o
nvidia-smi -L || true
nvcc --version | tail -n 2
make lib
go vet -tags cuda ./...
go test -tags cuda -count=1 -timeout 60m -v -run "$RUN" ./internal/backend
HELPER_BACKEND=cuda go test -tags cuda -count=1 -timeout 20m -v ./internal/helper
if [ "$BENCH" != 0 ]; then
	go test -tags cuda -run "^$" -bench CUDASearch -benchtime 50x -count 3 ./internal/backend
fi
'
