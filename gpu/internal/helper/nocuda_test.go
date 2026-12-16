//go:build !cuda

// This file stands in for the CUDA backend in helper tests built without the
// cuda tag, so HELPER_BACKEND=cuda skips instead of failing.

package helper

import (
	"testing"

	"github.com/rabbicse/distcache/gpu/internal/backend"
)

// cudaBackend skips the test: this build has no CUDA backend.
func cudaBackend(t *testing.T) backend.Backend {
	t.Skip("HELPER_BACKEND=cuda needs a build with the cuda tag")
	return nil
}
