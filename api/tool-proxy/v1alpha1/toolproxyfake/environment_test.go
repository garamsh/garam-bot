package toolproxyfake_test

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1/conformance"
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

// A tool server named outside loopback, which net/http would proxy, and which resolves nowhere.
const unresolvable = "https://mcp.example.invalid/mcp"

func TestProxy_SendsNoCallThroughTheEnvironmentsHTTPProxy(t *testing.T) {
	// The proxy's address is allowed, so SEC-4's check of the address dialed does not hide a proxied call.
	proxy := start(t, conformance.Place{Allowed: []netip.Prefix{environmentProxy}})
	bot := conformance.Bot{Namespace: "conformance", Name: "bot-env", UID: "env", Tools: []conformance.Tool{
		{Name: "remote", Server: unresolvable, Secret: "conformance-tool-secret-env"},
	}}
	proxy.SetBot(bot)
	credential, err := proxy.Credential(conformance.CredentialOptions{})
	require.NoError(t, err)
	body, err := json.Marshal(v1alpha1.TokenRequest{Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tool: "remote"})
	require.NoError(t, err)
	issued := post(t, proxy, proxy.IssueBase+v1alpha1.TokensPath, credential, body)
	require.Equal(t, http.StatusOK, issued.StatusCode)
	var token v1alpha1.ToolToken
	require.NoError(t, json.NewDecoder(issued.Body).Decode(&token))
	called := post(t, proxy, proxy.ToolBase+v1alpha1.ToolsPath+"remote", token.Token,
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	assert.Equal(t, http.StatusBadGateway, called.StatusCode, "control: a server that resolves nowhere is unreachable")
	assert.Zero(t, environmentProxied.Load(), "the proxy sent a call through the environment's HTTP proxy (SEC-4)")
}

func post(t *testing.T, proxy *conformance.Proxy, url, bearer string, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", strings.Join([]string{"application/json", "text/event-stream"}, ", "))
	response, err := proxy.Client.Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}
