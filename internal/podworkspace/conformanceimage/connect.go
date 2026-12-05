package main

import (
	"io"
	"net"
	"time"
)

// connect exits 0 where a TCP connection to args[0], a host:port, opens within five seconds, and 1
// with why on errOut where it does not. With args[1] the socket is bound to that interface first,
// which a process with no capability may do.
func connect(args []string, errOut io.Writer) int {
	if len(args) < 1 || len(args) > 2 {
		_, _ = io.WriteString(errOut, "usage: connect <host:port> [interface]\n")
		return 2
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	if len(args) == 2 {
		dialer.Control = bindTo(args[1])
	}
	conn, err := dialer.Dial("tcp", args[0])
	if err != nil {
		_, _ = io.WriteString(errOut, err.Error()+"\n")
		return 1
	}
	_ = conn.Close()

	return 0
}
