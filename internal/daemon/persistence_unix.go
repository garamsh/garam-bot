//go:build unix

package daemon

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByDaemon reports whether info is of a file the daemon's effective uid owns.
func ownedByDaemon(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
