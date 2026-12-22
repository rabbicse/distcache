//go:build cuda

// This file is the build with the cuda tag: the CUDA backend on device 0 is
// the default, and main falls back to the CPU backend if it cannot start.

package main

import "github.com/rabbicse/distcache/gpu/internal/backend"

// defaultBackend is the --backend default for this build.
const defaultBackend = "cuda"

// newCUDA opens the CUDA backend on device 0.
func newCUDA() (backend.Backend, error) {
	return backend.NewCUDA(0)
}
