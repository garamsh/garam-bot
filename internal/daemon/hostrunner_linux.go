package daemon

import (
	"os/exec"
	"syscall"
)

// stopWithParent has the kernel stop the child where the daemon is gone without stopping it: a host
// that cannot read its assignment keeps every part running.
func stopWithParent(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
