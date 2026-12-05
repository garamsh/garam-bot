//go:build !linux

package daemon

import "os/exec"

// stopWithParent does nothing where the kernel signals no child of a parent that is gone.
func stopWithParent(*exec.Cmd) {}
