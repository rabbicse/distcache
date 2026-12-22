//go:build !unix

// syncDir stub for platforms where directories cannot be fsynced: Windows
// refuses FlushFileBuffers on a directory handle ("Access is denied") and
// makes renames durable through the file system itself.

package cluster

func syncDir(string) error { return nil }
