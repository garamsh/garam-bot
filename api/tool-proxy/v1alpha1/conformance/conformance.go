// Package conformance is interface 8's suite (conformance.md): Run starts the proxy under test for each
// case through its Subject, runs the case's tool servers and federated issuer itself, and reaches the
// proxy through its two surfaces alone.
package conformance

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
// certificates chain to, which the proxy trusts for its upstreams.
type Place struct {
	Roots *x509.CertPool
}

// CredentialOptions shape an issuer's credential, so ISS-1's refusals can be shown.
type CredentialOptions struct {
	// Issuer is the issuer named. Empty is the one the proxy serves.
	Issuer string
	// Audience is the credential's audience. Empty is v1alpha1.Audience.
	Audience string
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
}

// Subject starts a proxy for one case.
type Subject struct {
	Start func(t *testing.T, place Place) *Proxy
}

// Run runs every case against subject, one after another.
func Run(t *testing.T, subject Subject) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, newEnv(t, subject)) })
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
}

func newEnv(t *testing.T, subject Subject) *env {
	tools := &servers{}
	toolServer := httptest.NewTLSServer(tools)
	t.Cleanup(toolServer.Close)
	tools.base = toolServer.URL
	exchange := &issuer{}
	issuerServer := httptest.NewTLSServer(exchange)
	t.Cleanup(issuerServer.Close)
	exchange.base = issuerServer.URL
	roots := x509.NewCertPool()
	roots.AddCert(toolServer.Certificate())
	roots.AddCert(issuerServer.Certificate())
	proxy := subject.Start(t, Place{Roots: roots})
	require.NotNil(t, proxy)
	require.NotEqual(t, proxy.ToolBase, proxy.IssueBase, "T-2: the two surfaces share a base URL")
	return &env{Proxy: proxy, tools: tools, issuer: exchange}
}

// answer is one answer the suite read.
type answer struct {
	status int
	header http.Header
	body   []byte
	code   v1alpha1.Code
}

func (e *env) do(t *testing.T, method, rawURL, token string, body io.Reader, header http.Header) answer {
	t.Helper()
	request, err := http.NewRequest(method, rawURL, body)
	require.NoError(t, err)
	for name, values := range header {
		request.Header[name] = values
	}
	if token != "" {
		request.Header.Set(v1alpha1.HeaderAuthorization, "Bearer "+token)
	}
	response, err := e.Client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	a := answer{status: response.StatusCode, header: response.Header, body: read}
	if response.Header.Get("Content-Type") == "application/json" && response.StatusCode >= 400 {
		var refusal v1alpha1.ErrorBody
		if json.Unmarshal(read, &refusal) == nil {
			a.code = refusal.Error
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
	Header              http.Header
	Body                []byte
}

// script is how a tool server answers its next call.
type script struct {
	redirect bool
	stream   bool
	// hold, where set, holds a stream after its first event until it is closed.
	hold chan struct{}
	// hangUp ends a stream after its first event, or the call with no answer.
	hangUp bool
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
	s.seen = append(s.seen, seen{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	sc := s.script
	s.script = nil
	s.mu.Unlock()
	switch {
	case sc == nil:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "session-1")
		w.Header().Set("Set-Cookie", "upstream=1")
		w.Header().Set("X-Tool-Server", "answered")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"conformance","version":"0"}}}`)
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
	refuse, redirect, expiresIn := i.refuse, i.redirect, i.expiresIn
	i.issued++
	n := i.issued
	i.mu.Unlock()
	switch {
	case redirect:
		http.Redirect(w, r, i.base+"/redirected", http.StatusTemporaryRedirect)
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
