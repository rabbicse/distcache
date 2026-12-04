//go:build !unix

package secretfile

import "io/fs"

// fileOwner reports that file ownership is unavailable on this platform, so
// only the regular-file and content checks apply.
func fileOwner(fs.FileInfo) (int, bool) { return 0, false }
