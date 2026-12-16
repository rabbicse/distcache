//go:build cuda

// This file gives the helper tests the CUDA backend when HELPER_BACKEND=cuda
// in a build with the cuda tag.

package helper

import (
	"testing"

	"github.com/rabbicse/distcache/gpu/internal/backend"
)

// cudaBackend returns the CUDA backend on device 0, failing the test when
// there is none: HELPER_BACKEND=cuda asks for it explicitly.
func cudaBackend(t *testing.T) backend.Backend {
	t.Helper()
	b, err := backend.NewCUDA(0)
	if err != nil {
		t.Fatalf("HELPER_BACKEND=cuda: %v", err)
	}
	return b
}
