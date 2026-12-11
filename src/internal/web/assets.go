// Versioned static asset URLs, so a browser never pairs new pages with an
// old cached stylesheet or script after an upgrade.

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
)

// assetVersion is a short hash of every embedded static file. Pages link to
// assets as /static/<name>?v=<assetVersion>, so any change to any asset gives
// every page new URLs.
var assetVersion = hashStatic(staticFS)

// assetURL is the template function "asset": the versioned URL of a file in
// the static directory.
func assetURL(name string) string {
	return "/static/" + name + "?v=" + assetVersion
}

// hashStatic hashes the names and contents of all files under fsys, in the
// walk order fs.WalkDir guarantees (lexical), so the result is stable.
func hashStatic(fsys fs.FS) string {
	h := sha256.New()
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}
