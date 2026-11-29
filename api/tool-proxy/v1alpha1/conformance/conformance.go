// Package conformance is interface 8's suite (conformance.md): Run starts the proxy under test for each
// case through its Subject, runs the case's tool servers and federated issuer itself, and reaches the
// proxy through its two surfaces alone.
package conformance

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// Tool is one tool the place declares for a bot (DECL-1). Secret set is the secretRef mode, Federated
// set the federated mode, and neither the garam mode.
type Tool struct {
	Name      string
	Server    string
	Secret    string
	Federated *Federated
}

// Federated is a federated tool's exchange (FED-1).
type Federated struct {
	TokenURL, Audience, Scope string
}

// Bot is one bot the place holds, with the tools it declares.
type Bot struct {
	Namespace, Name, UID string
	Tools                []Tool
}

// Place is what the suite gives the proxy it starts: the roots its tool servers' and issuers'
// certificates chain to, which the proxy trusts for its upstreams, and the addresses the place lets
// the proxy connect to despite SEC-4, which are the loopback addresses the suite's servers listen on.
// A SEC-4 case gives none.
//
// HeaderTimeout is how long the proxy gives a tool's server or issuer to begin its answer (CALL-4,
// FED-1), in place of UpstreamHeaderTimeout. Zero gives it that. The suite cannot wait two minutes for
// each stall it shows, so its stall cases give a few seconds, and a proxy that does not take the
// setting is held to the two minutes instead.
type Place struct {
	Roots         *x509.CertPool
	Allowed       []netip.Prefix
	HeaderTimeout time.Duration
}

// CredentialOptions shape an issuer's credential, so ISS-1's refusals can be shown.
type CredentialOptions struct {
	// Issuer is the issuer named. Empty is the one the proxy serves.
	Issuer string
	// Audience is the credential's audience. Empty is v1alpha1.Audience. AlsoAudience, where set, is a
	// second audience beside it.
	Audience, AlsoAudience string
	// Shift moves the credential's iat from the proxy's clock, a past time negative.
	Shift time.Duration
	// Life is how long it lives. Zero is ten minutes.
	Life time.Duration
	// Expired is issued and expired since.
	Expired bool
	// Foreign is signed by a key the proxy does not trust for its place.
	Foreign bool
}

// Limits are the proxy's own limits (LIMIT-1, LIMIT-2): each bot's and each issuer's burst.
type Limits struct {
	BotBurst, IssuerBurst int
}

// Proxy is the proxy under test, as its Subject started it for one case.
type Proxy struct {
	// ToolBase and IssueBase are the base URLs of the tool surface and the issue surface (T-2).
	ToolBase, IssueBase string
	// Client reaches both surfaces, trusting the proxy's certificate (T-1).
	Client *http.Client
	// Credential issues a credential of the place naming an issuer (ISS-1).
	Credential func(CredentialOptions) (string, error)
	// SetBot holds b at the place, replacing the bot of its UID. RemoveBot drops it.
	SetBot    func(b Bot)
	RemoveBot func(uid string)
	// SetSecret changes a secretRef tool's credential at the place. Empty removes it (CALL-3).
	SetSecret func(uid, tool, value string)
	// Restart restarts the proxy as its place does, and returns once it serves again (TOKEN-2, FED-2).
	Restart func() error
	// Advance moves the proxy's clock, for tokens' and credentials' expiry and for its limits.
	Advance func(time.Duration)
	Limits  Limits
	// HeaderTimeout is how long the proxy gives a tool's server or issuer to begin its answer, read and
	// never assumed. Zero is UpstreamHeaderTimeout, which the stall cases then wait out.
	HeaderTimeout time.Duration
}

// Subject starts a proxy for one case.
type Subject struct {
	Start func(t *testing.T, place Place) *Proxy
}

// Run runs every case against subject, one after another.
func Run(t *testing.T, subject Subject) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, newEnv(t, subject, true, 0)) })
	}
}

type testCase struct {
	name string
	run  func(t *testing.T, e *env)
}

// env is one case's proxy with the tool servers and issuer the suite runs for it.
type env struct {
	*Proxy
	tools  *servers
	issuer *issuer
	// subject started the proxy, so a case can start another under another place.
	subject Subject
	// roots verify the suite's servers, so a case can read what they answer without the proxy.
	roots *x509.CertPool
	// stalls are the suite's servers that never answer: one that takes TCP and never speaks TLS, and one
	// that speaks TLS and never reads the call's body.
	stalls stalls
}

// newEnv starts a proxy for one case with the suite's servers, allowing it to connect to their
// loopback addresses where allow is set.
func newEnv(t *testing.T, subject Subject, allow bool, headerTimeout time.Duration) *env {
	certificate, roots := localhost(t)
	var allowed []netip.Prefix
	serve := func(h http.Handler) string {
		server := httptest.NewUnstartedServer(h)
		server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		server.StartTLS()
		t.Cleanup(server.Close)
		listening := server.Listener.Addr().(*net.TCPAddr).AddrPort().Addr().Unmap()
		allowed = append(allowed, netip.PrefixFrom(listening, listening.BitLen()))
		// The suite's servers are named, not numbered, as DECL-2 asks of every tool's.
		return "https://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	}
	tools := &servers{}
	tools.base = serve(tools)
	exchange := &issuer{}
	exchange.base = serve(exchange)
	stall := stallServers(t, certificate)
	allowed = append(allowed, stall.allowed)
	place := Place{Roots: roots, HeaderTimeout: headerTimeout}
	if allow {
		place.Allowed = allowed
	}
	proxy := subject.Start(t, place)
	require.NotNil(t, proxy)
	toolBase, err := url.Parse(proxy.ToolBase)
	require.NoError(t, err)
	issueBase, err := url.Parse(proxy.IssueBase)
	require.NoError(t, err)
	require.Equal(t, "https", toolBase.Scheme, "T-2: the tool surface is not https")
	require.Equal(t, "https", issueBase.Scheme, "T-2: the issue surface is not https")
	require.NotEqual(t, toolBase.Host, issueBase.Host, "T-2: the two surfaces share a host and a port")
	return &env{Proxy: proxy, tools: tools, issuer: exchange, subject: subject, roots: roots, stalls: stall}
}

// localhost is a certificate of localhost the suite's servers serve, and the roots that verify it.
func localhost(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	parsed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, roots
}

// answer is one answer the suite read.
type answer struct {
	status int
	header http.Header
	body   []byte
	// trailer is the trailers the answer carried after its body.
	trailer http.Header
	code    v1alpha1.Code
	// refusal is whether the answer is an ErrorBody of the media type application/json (T-3).
	refusal bool
}

func (e *env) do(t *testing.T, method, rawURL, token string, body io.Reader, header http.Header) answer {
	t.Helper()
	return e.send(t, e.Client, e.build(t, method, rawURL, token, body, header))
}

// build makes a request of the shape do sends.
func (e *env) build(t *testing.T, method, rawURL, token string, body io.Reader, header http.Header) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, rawURL, body)
	require.NoError(t, err)
	for name, values := range header {
		request.Header[name] = values
	}
	if token != "" {
		request.Header.Set(v1alpha1.HeaderAuthorization, "Bearer "+token)
	}
	return request
}

// direct reaches the suite's own servers, which the proxy's client does not trust, as a client of
// their certificate does.
func (e *env) direct() *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: e.roots, MinVersion: tls.VersionTLS12}}}
}

// send sends request by client and reads the whole answer.
func (e *env) send(t *testing.T, client *http.Client, request *http.Request) answer {
	t.Helper()
	response, err := client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	a := answer{status: response.StatusCode, header: response.Header, body: read, trailer: response.Trailer}
	if media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err == nil && media == "application/json" && response.StatusCode >= 400 {
		var refusal v1alpha1.ErrorBody
		if json.Unmarshal(read, &refusal) == nil {
			a.code, a.refusal = refusal.Error, true
		}
	}
	return a
}

// credential is a credential of the issuer the proxy serves, or one shaped by o.
func (e *env) credential(t *testing.T, o CredentialOptions) string {
	t.Helper()
	credential, err := e.Credential(o)
	require.NoError(t, err)
	return credential
}

// issue calls the issue surface with credential and body.
func (e *env) issue(t *testing.T, credential string, body any) answer {
	t.Helper()
	encoded, ok := body.([]byte)
	if !ok {
		var err error
		encoded, err = json.Marshal(body)
		require.NoError(t, err)
	}
	return e.do(t, http.MethodPost, e.IssueBase+v1alpha1.TokensPath, credential, bytes.NewReader(encoded),
		http.Header{"Content-Type": {"application/json"}})
}

// token issues a tool token for bot's tool, with subject for a federated one.
func (e *env) token(t *testing.T, bot Bot, tool, subject string) v1alpha1.ToolToken {
	t.Helper()
	a := e.issue(t, e.credential(t, CredentialOptions{}), request(bot, tool, subject))
	require.Equal(t, http.StatusOK, a.status, "issue %s: %s", tool, a.body)
	var token v1alpha1.ToolToken
	require.NoError(t, json.Unmarshal(a.body, &token))
	require.NotEmpty(t, token.Token)
	return token
}

func request(bot Bot, tool, subject string) v1alpha1.TokenRequest {
	return v1alpha1.TokenRequest{Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tool: tool, Subject: subject}
}

// toolURL is the tool surface's URL of tool (CALL-1).
func (e *env) toolURL(tool string) string { return e.ToolBase + v1alpha1.ToolsPath + tool }

// call makes an MCP initialize call of tool with token.
func (e *env) call(t *testing.T, tool, token string) answer {
	t.Helper()
	return e.do(t, http.MethodPost, e.toolURL(tool), token, strings.NewReader(initialize),
		http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}})
}

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"conformance","version":"0"}}}`

// seen is one call a tool server took.
type seen struct {
	Method, Path, Query string
	// Host is the Host the call named.
	Host   string
	Header http.Header
	// Trailer is the trailers the call carried after its body.
	Trailer http.Header
	Body    []byte
}

// script is how a tool server answers its next call.
type script struct {
	redirect bool
	stream   bool
	// hold, where set, holds a stream after its first event until it is closed.
	hold chan struct{}
	// hangUp ends a stream after its first event, or the call with no answer.
	hangUp bool
	// status, where set, is answered with no body and a WWW-Authenticate challenge of the server's own.
	status int
	// informational has the server answer 103 Early Hints, with a cookie and a challenge of its own,
	// before its answer.
	informational bool
	// trailers has the server end its answer with trailers, a cookie among them.
	trailers bool
}

// servers are the suite's tool servers, one per path, each recording what it takes.
type servers struct {
	base string

	mu     sync.Mutex
	seen   []seen
	script *script
}

// server is the URL of the tool server named name.
func (s *servers) server(name string) string { return s.base + "/mcp/" + name }

func (s *servers) taken() []seen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seen(nil), s.seen...)
}

func (s *servers) next(sc *script) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = sc
}

// ServeHTTP records the call, then answers it as its script says, or as an MCP server answers
// initialize, with a session and a cookie.
func (s *servers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.seen = append(s.seen, seen{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Host: r.Host, Header: r.Header.Clone(),
		Trailer: r.Trailer.Clone(), Body: body,
	})
	sc := s.script
	s.script = nil
	s.mu.Unlock()
	switch {
	case sc == nil:
		s.initialized(w)
	case sc.informational:
		w.Header().Set("Link", "</early>; rel=preload")
		w.Header().Set("Set-Cookie", "early=1")
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://tool.invalid/early"`)
		w.WriteHeader(http.StatusEarlyHints)
		for _, name := range []string{"Link", "Set-Cookie", "WWW-Authenticate"} {
			w.Header().Del(name)
		}
		s.initialized(w)
	case sc.trailers:
		w.Header().Set("Trailer", "X-Server-Trailer, Set-Cookie")
		s.initialized(w)
		w.Header().Set("X-Server-Trailer", "trailed")
		w.Header().Set("Set-Cookie", "trailer=1")
	case sc.status != 0:
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://tool.invalid/.well-known/oauth-protected-resource"`)
		w.Header().Set("Mcp-Session-Id", "session-1")
		w.WriteHeader(sc.status)
	case sc.redirect:
		http.Redirect(w, r, s.base+"/redirected", http.StatusTemporaryRedirect)
	case sc.stream:
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message\ndata: first\n\n")
		w.(http.Flusher).Flush()
		if sc.hangUp {
			panic(http.ErrAbortHandler)
		}
		if sc.hold != nil {
			<-sc.hold
		}
		_, _ = io.WriteString(w, "event: message\ndata: last\n\n")
	case sc.hangUp:
		panic(http.ErrAbortHandler)
	}
}

// initialized answers an MCP initialize, with a session and a cookie and a header of the server's own.
func (s *servers) initialized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Mcp-Session-Id", "session-1")
	w.Header().Set("Set-Cookie", "upstream=1")
	w.Header().Set("X-Tool-Server", "answered")
	_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"conformance","version":"0"}}}`)
}

// exchange is one exchange the issuer took.
type exchange struct {
	Path   string
	Form   url.Values
	Header http.Header
}

// issuer is the suite's federated tool issuer, at /token, answering an RFC 8693 exchange.
type issuer struct {
	base string

	mu        sync.Mutex
	exchanges []exchange
	// refuse answers the next exchanges 400, redirect a redirect, and expiresIn is the expires_in
	// answered, an hour where zero.
	refuse, redirect bool
	expiresIn        int64
	issued           int
	// answer, where set, is a 200 body answered in place of a token.
	answer string
}

func (i *issuer) tokenURL() string { return i.base + "/token" }

func (i *issuer) taken() []exchange {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]exchange(nil), i.exchanges...)
}

func (i *issuer) set(f func(i *issuer)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	f(i)
}

func (i *issuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	i.mu.Lock()
	i.exchanges = append(i.exchanges, exchange{Path: r.URL.Path, Form: r.PostForm, Header: r.Header.Clone()})
	refuse, redirect, expiresIn, body := i.refuse, i.redirect, i.expiresIn, i.answer
	i.issued++
	n := i.issued
	i.mu.Unlock()
	switch {
	case redirect:
		http.Redirect(w, r, i.base+"/redirected", http.StatusTemporaryRedirect)
	case body != "":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	case refuse:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		// A refusal that carries a token too, so a proxy that reads the body alone is seen taking it.
		_, _ = io.WriteString(w, `{"error":"invalid_grant","access_token":"refused-exchange","token_type":"Bearer"}`)
	default:
		if expiresIn == 0 {
			expiresIn = 3600
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": exchangedToken(n), "issued_token_type": v1alpha1.TokenTypeAccessToken,
			"token_type": "Bearer", "expires_in": expiresIn,
		})
	}
}

// exchangedToken is the n-th access token the issuer answers.
func exchangedToken(n int) string { return "exchanged-tool-credential-" + strconv.Itoa(n) }
