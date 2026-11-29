package toolproxy_test

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// environmentProxied counts the connections an HTTP proxy named by the environment takes, at
// environmentProxy. TestMain names it before any test runs, since net/http reads the environment's
// proxy once per process.
var (
	environmentProxied atomic.Int64
	environmentProxy   netip.Prefix
)

func TestMain(m *testing.M) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	address := listener.Addr().(*net.TCPAddr).AddrPort().Addr()
	environmentProxy = netip.PrefixFrom(address, address.BitLen())
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			environmentProxied.Add(1)
			_ = conn.Close()
		}
	}()
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		_ = os.Setenv(name, "http://"+listener.Addr().String())
	}
	_ = os.Unsetenv("NO_PROXY")
	_ = os.Unsetenv("no_proxy")
	os.Exit(m.Run())
}

func TestProxy_SendsNoCallThroughTheEnvironmentsHTTPProxy(t *testing.T) {
	// The proxy's address is allowed, so SEC-4's check of the address dialed does not hide a proxied
	// call.
	r := newRig(t, nil, func(c *toolproxy.Config) { c.Allowed = append(c.Allowed, environmentProxy) })
	// A server named outside loopback, which net/http would proxy, and which resolves nowhere.
	server, err := url.Parse("https://mcp.example.invalid/mcp")
	require.NoError(t, err)
	r.place.set(r.bot, map[string]toolproxy.Tool{"remote": {Name: "remote", Server: server, Mode: toolproxy.ModeSecretRef}})
	r.place.setSecret(r.bot.UID, "remote", toolSecret)
	answer := call(r.proxy, "remote", r.token("remote"))
	assert.Equal(t, http.StatusBadGateway, answer.Code, "control: a server that resolves nowhere is unreachable")
	assert.Zero(t, environmentProxied.Load(), "the proxy sent a call through the environment's HTTP proxy (SEC-4)")
}
