//go:build !unix

package daemon

import "io/fs"

// ownedByDaemon reports false: outside Unix a file's owner is not read, so the daemon refuses its
// state directory there, as T-4 admits no peer there.
func ownedByDaemon(fs.FileInfo) bool { return false }
