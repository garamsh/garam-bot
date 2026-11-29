package main

import (
	"errors"
	"io"
	"net"
	"strconv"
)

// loopbacks are the addresses dial tries, in order: a workspace may listen on either family.
var loopbacks = []string{"127.0.0.1", "::1"}

// dial joins in and out to TCP port on the loopback, until the peer or in ends, and ends the
// connection's write side when in ends so the peer reads EOF.
func dial(port string, in io.Reader, out io.Writer) error {
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("dial: port is not 1 to 65535")
	}
	var conn net.Conn
	var err error
	for _, host := range loopbacks {
		if conn, err = net.Dial("tcp", net.JoinHostPort(host, port)); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	defer conn.Close()

	go func() {
		_, _ = io.Copy(conn, in)
		_ = conn.(*net.TCPConn).CloseWrite()
	}()
	_, err = io.Copy(out, conn)

	return err
}
