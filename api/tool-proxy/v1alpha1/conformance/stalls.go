package conformance

import (
	"crypto/tls"
	"net"
	"net/netip"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// stalls are the suite's servers that never answer (CALL-4, FED-1), each at a loopback address the
// place allows.
type stalls struct {
	// allowed is the address both listen on.
	allowed netip.Prefix
	// handshake is a server that takes the connection and never speaks TLS.
	handshake string
	// body is a server that speaks TLS and takes no more of the call than its window holds, so a call's
	// body fills the window and its sending stalls.
	body string
}

// stallServers starts both, until the case ends.
func stallServers(t *testing.T, certificate tls.Certificate) stalls {
	t.Helper()
	listen := func(speak bool) (string, netip.Prefix) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		done := make(chan struct{})
		t.Cleanup(func() { close(done); _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer func() { _ = conn.Close() }()
					_ = conn.(*net.TCPConn).SetReadBuffer(1024)
					if speak {
						_ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}).Handshake()
					}
					<-done
				}()
			}
		}()
		address := listener.Addr().(*net.TCPAddr)
		return "https://localhost:" + strconv.Itoa(address.Port), netip.PrefixFrom(address.AddrPort().Addr(), 32)
	}
	var s stalls
	s.handshake, s.allowed = listen(false)
	s.body, _ = listen(true)
	return s
}
