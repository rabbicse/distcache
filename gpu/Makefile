# Makefile for the distcache-gpu helper's CUDA build. The kernels are built
# with nvcc into internal/backend/libdckernels.a, which cuda.go links through
# cgo; then the Go code is built with the cuda tag. Without CUDA, plain
# `go build ./...` builds the CPU-only helper and needs none of this.

NVCC ?= nvcc
GO ?= go
BACKEND := internal/backend

# -fmad=false keeps every multiply and add separately rounded, as the CPU
# reference computes them; the kernels also use explicit __f*_rn intrinsics.
NVCCFLAGS := -arch=sm_52 -gencode arch=compute_52,code=compute_52 -fmad=false -O3 \
	-ftz=false -prec-div=true -prec-sqrt=true -Xcompiler -fPIC

.PHONY: lib build test-cuda bench-cuda clean

lib: $(BACKEND)/libdckernels.a

$(BACKEND)/libdckernels.a: $(BACKEND)/kernels.cu $(BACKEND)/kernels.h
	$(NVCC) $(NVCCFLAGS) -c $(BACKEND)/kernels.cu -o $(BACKEND)/kernels.o
	ar rcs $@ $(BACKEND)/kernels.o

build: lib
	CGO_ENABLED=1 $(GO) build -tags cuda -o bin/distcache-gpu ./cmd/distcache-gpu

test-cuda: lib
	$(GO) vet -tags cuda ./...
	$(GO) test -tags cuda -count=1 -timeout 60m -v ./internal/backend
	HELPER_BACKEND=cuda $(GO) test -tags cuda -count=1 -timeout 20m -v ./internal/helper

bench-cuda: lib
	$(GO) test -tags cuda -run '^$$' -bench CUDASearch -benchtime 50x -count 3 ./internal/backend

clean:
	rm -f $(BACKEND)/libdckernels.a $(BACKEND)/kernels.o bin/distcache-gpu
