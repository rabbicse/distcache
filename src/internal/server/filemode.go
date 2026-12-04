// File modes of the server's on-disk data: the mode constants and the startup
// check that warns about data files that other users can read.
package server

import (
	"os"
	"runtime"
)

// dataFileMode is the permission requested for every snapshot, AOF, rewrite
// temp and full-sync temp file. The process umask can only tighten it.
const dataFileMode os.FileMode = 0o600

// secretFileMode is the permission of a file that holds a secret, such as the
// generated password file.
const secretFileMode os.FileMode = 0o600

// warnLooseFileModes logs one warning for each existing snapshot or AOF file
// that group or others can access. It never changes a mode and never reads
// file contents. It does nothing on Windows, which has no Unix mode bits.
func (s *Server) warnLooseFileModes() {
	if runtime.GOOS == "windows" {
		return
	}
	for _, path := range []string{s.snapshotPath(), s.propagator.aofPath()} {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if mode := st.Mode().Perm(); mode&0o077 != 0 {
			s.log.Warn(path + " is readable by other users (mode " + modeOctal(mode) + "); run chmod 600 " + path)
		}
	}
}

// modeOctal formats the permission bits of m as four octal digits, as in 0644.
func modeOctal(m os.FileMode) string {
	const digits = "01234567"
	b := []byte{'0', 0, 0, 0}
	for i := 3; i >= 1; i-- {
		b[i] = digits[m&7]
		m >>= 3
	}
	return string(b)
}
