//go:build !cuda

// This file is the build without the cuda tag: the CPU backend is the
// default and asking for cuda is an error. The cuda-tagged build supplies its
// own defaultBackend and newCUDA.

package main

import (
	"errors"

	"github.com/rabbicse/distcache/gpu/internal/backend"
)

// defaultBackend is the --backend default for this build.
const defaultBackend = "cpu"

// newCUDA reports that this build has no CUDA backend.
func newCUDA() (backend.Backend, error) {
	return nil, errors.New("distcache-gpu was built without the cuda tag")
}
