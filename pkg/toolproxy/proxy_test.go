package toolproxy_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	toolproxyapi "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// The marks a test looks for in what the proxy logs and answers.
const (
	toolSecret = "unit-tool-secret"
	subject    = "unit-subject-token"
)

// rig is a proxy over a memoryPlace, with one tool server and one federated issuer, called in
// process.
type rig struct {
	t       *testing.T
	place   *memoryPlace
	issuers *jwtIssuers
	key     *ecdsa.PrivateKey
	logs    *bytes.Buffer
	// roots verify the rig's servers.
	roots *x509.CertPool
	proxy *toolproxy.Proxy
	bot   toolproxy.Bot
}

// loopback are the addresses a rig's servers listen on, which its proxy is allowed despite SEC-4.
var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}

// localhost is a certificate of localhost a test's servers serve, and the roots that verify it.
func localhost(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key := newKey(t)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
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

func newRig(t *testing.T, issuers *jwtIssuers, change func(*toolproxy.Config)) *rig {
	t.Helper()
	certificate, roots := localhost(t)
	serve := func(h http.Handler) string {
		server := httptest.NewUnstartedServer(h)
		server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		server.StartTLS()
		t.Cleanup(server.Close)
		return "https://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	}
	server := serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	issuer := serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	r := &rig{t: t, place: &memoryPlace{}, key: newKey(t), logs: &bytes.Buffer{},
		bot: toolproxy.Bot{Namespace: "ns", Name: "bot", UID: "uid-1"}}
	if issuers == nil {
		issuers = &jwtIssuers{key: newKey(t), now: time.Now}
	}
	r.issuers = issuers
	at := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		return u
	}
	r.place.set(r.bot, map[string]toolproxy.Tool{
		"github":   {Name: "github", Server: at(server + "/mcp"), Mode: toolproxy.ModeSecretRef},
		"redirect": {Name: "redirect", Server: at(server + "/redirect"), Mode: toolproxy.ModeSecretRef},
		"deploy": {Name: "deploy", Server: at(server + "/mcp"), Mode: toolproxy.ModeFederated,
			Federated: toolproxy.Federated{TokenURL: at(issuer + "/token"), Audience: "unit.example.com"}},
	})
	r.roots = roots
	r.place.setSecret(r.bot.UID, "github", toolSecret)
	r.place.setSecret(r.bot.UID, "redirect", toolSecret)
	config := toolproxy.Config{
		Place: r.place, Keys: issuers, Pods: issuers, Issuer: connector, SigningKey: r.key,
		Roots: r.roots, Allowed: loopback,
		Log: slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if change != nil {
		change(&config)
	}
	p, err := toolproxy.New(config)
	require.NoError(t, err)
	r.proxy = p
	return r
}

func (r *rig) issue(tool, subject string) *httptest.ResponseRecorder {
	r.t.Helper()
	credential, err := r.issuers.issue(connector, "", time.Now(), 0)
	require.NoError(r.t, err)
	body, _ := json.Marshal(toolproxyapi.TokenRequest{Namespace: r.bot.Namespace, Name: r.bot.Name, UID: r.bot.UID, Tool: tool, Subject: subject})
	request := httptest.NewRequest(http.MethodPost, toolproxyapi.TokensPath, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+credential)
	answer := httptest.NewRecorder()
	r.proxy.IssueSurface().ServeHTTP(answer, request)
	return answer
}

func (r *rig) token(tool string) string {
	r.t.Helper()
	answer := r.issue(tool, "")
	require.Equal(r.t, http.StatusOK, answer.Code, answer.Body.String())
	var token toolproxyapi.ToolToken
	require.NoError(r.t, json.Unmarshal(answer.Body.Bytes(), &token))
	return token.Token
}

func call(p *toolproxy.Proxy, tool, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, toolproxyapi.ToolsPath+tool, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	answer := httptest.NewRecorder()
	p.ToolSurface().ServeHTTP(answer, request)
	return answer
}

func TestNew_RefusesAConfigWithoutItsPortsIssuerOrKeyOrOfATokenUnderASecond(t *testing.T) {
	place, issuers := &memoryPlace{}, &jwtIssuers{key: newKey(t), now: time.Now}
	whole := toolproxy.Config{Place: place, Keys: issuers, Pods: issuers, Issuer: connector, SigningKey: newKey(t)}
	_, err := toolproxy.New(whole)
	require.NoError(t, err, "control: a whole config")
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	for name, change := range map[string]func(*toolproxy.Config){
		"no place":                 func(c *toolproxy.Config) { c.Place = nil },
		"no keys":                  func(c *toolproxy.Config) { c.Keys = nil },
		"no Pods":                  func(c *toolproxy.Config) { c.Pods = nil },
		"no issuer":                func(c *toolproxy.Config) { c.Issuer = "" },
		"no signing key":           func(c *toolproxy.Config) { c.SigningKey = nil },
		"a P-384 signing key":      func(c *toolproxy.Config) { c.SigningKey = p384 },
		"a token of 500 ms":        func(c *toolproxy.Config) { c.TokenLife = 500 * time.Millisecond },
		"a token of a negative":    func(c *toolproxy.Config) { c.TokenLife = -time.Second },
		"Pods and the binding off": func(c *toolproxy.Config) { c.PodBindingOff = true },
	} {
		config := whole
		change(&config)
		_, err := toolproxy.New(config)
		assert.Error(t, err, name)
	}
	second := whole
	second.TokenLife = time.Second
	_, err = toolproxy.New(second)
	assert.NoError(t, err, "control: a token of a second")
	off := whole
	off.Pods, off.PodBindingOff = nil, true
	_, err = toolproxy.New(off)
	assert.NoError(t, err, "control: no Pods and the binding off")
}

func TestProxy_AnswersACredentialItCannotCheck503(t *testing.T) {
	for name, issuers := range map[string]*jwtIssuers{
		"unread keys":   {key: newKey(t), now: time.Now, keysUnread: true},
		"an unread Pod": {key: newKey(t), now: time.Now, podsUnread: true},
	} {
		r := newRig(t, issuers, nil)
		answer := r.issue("github", "")
		assert.Equal(t, http.StatusServiceUnavailable, answer.Code, "%s: %s", name, answer.Body.String())
		assert.Contains(t, answer.Body.String(), string(toolproxyapi.CodeTemporarilyUnavailable), name)
		assert.Equal(t, "10", answer.Header().Get("Retry-After"), name)
	}
	r := newRig(t, nil, nil)
	assert.Equal(t, http.StatusOK, r.issue("github", "").Code, "control: keys and a live Pod read")
}

func TestProxy_RefusesACredentialOfAPodThatIsNotLiveAndReadsItOnlyForTheServedIssuer(t *testing.T) {
	issuers := &jwtIssuers{key: newKey(t), now: time.Now, gone: true}
	r := newRig(t, issuers, nil)
	answer := r.issue("github", "")
	assert.Equal(t, http.StatusUnauthorized, answer.Code, answer.Body.String())
	assert.Equal(t, 1, issuers.podReads)
	again := r.issue("github", "")
	assert.Equal(t, http.StatusUnauthorized, again.Code, "a Pod found not live was taken within ten seconds: %s", again.Body.String())
	assert.Equal(t, 1, issuers.podReads, "a Pod found not live was read again within ten seconds")
	another, err := issuers.issue("system:serviceaccount:elsewhere:someone", "", time.Now(), 0)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, toolproxyapi.TokensPath, strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer "+another)
	refused := httptest.NewRecorder()
	r.proxy.IssueSurface().ServeHTTP(refused, request)
	assert.Equal(t, http.StatusForbidden, refused.Code, "another issuer is forbidden")
	assert.Equal(t, 1, issuers.podReads, "another issuer's Pod is not read, in a namespace the proxy may not read")
}

func TestProxy_TakesATokenOfAKeyItReplacedAndRefusesOneOfAKeyItWasNotGiven(t *testing.T) {
	r := newRig(t, nil, nil)
	token := r.token("github")
	replaced := r.key
	rotated := newRig(t, r.issuers, func(c *toolproxy.Config) {
		c.Place, c.Roots = r.place, r.roots
		c.PreviousKeys = []*ecdsa.PublicKey{&replaced.PublicKey}
	})
	assert.Equal(t, http.StatusOK, call(rotated.proxy, "github", token).Code, "a token of the key the proxy replaced")
	unrelated := newRig(t, r.issuers, func(c *toolproxy.Config) { c.Place, c.Roots = r.place, r.roots })
	assert.Equal(t, http.StatusUnauthorized, call(unrelated.proxy, "github", token).Code, "control: a proxy not given the key")
}

// answeringPlace answers the github tool of place with credential and err, from one reading.
type answeringPlace struct {
	place      *memoryPlace
	credential string
	err        error
}

func (a answeringPlace) Tool(ctx context.Context, bot toolproxy.Bot, name string) (toolproxy.Tool, string, error) {
	tool, _, err := a.place.Tool(ctx, bot, name)
	if err != nil || name != "github" {
		return tool, "", err
	}
	return tool, a.credential, a.err
}

func TestProxy_SendsNoCallWhereThePlaceAnswersAnEmptyCredentialOrAnError(t *testing.T) {
	base := newRig(t, nil, nil)
	token := base.token("github")
	for name, place := range map[string]answeringPlace{
		"an empty credential":     {place: base.place},
		"a value beside an error": {place: base.place, credential: toolSecret, err: errors.New("the Secret could not be read")},
	} {
		r := newRig(t, base.issuers, func(c *toolproxy.Config) { c.Place, c.SigningKey, c.Roots = place, base.key, base.roots })
		answer := call(r.proxy, "github", token)
		assert.Equal(t, http.StatusServiceUnavailable, answer.Code, "%s: %s", name, answer.Body.String())
		assert.NotContains(t, r.logs.String(), toolSecret, name)
	}
	r := newRig(t, base.issuers, func(c *toolproxy.Config) {
		c.Place, c.SigningKey, c.Roots = answeringPlace{place: base.place, credential: toolSecret}, base.key, base.roots
	})
	assert.Equal(t, http.StatusOK, call(r.proxy, "github", token).Code, "control: a credential and no error")
}

func TestProxy_LogsNoCredentialTokenOrSubject(t *testing.T) {
	r := newRig(t, nil, nil)
	token := r.token("github")
	redirect := r.token("redirect")
	require.Equal(t, http.StatusBadGateway, r.issue("deploy", subject).Code, "the exchange is refused")
	require.Equal(t, http.StatusBadGateway, call(r.proxy, "redirect", redirect).Code, "the server redirects")
	require.Equal(t, http.StatusOK, call(r.proxy, "github", token).Code)
	r.place.setSecret(r.bot.UID, "github", "")
	require.Equal(t, http.StatusServiceUnavailable, call(r.proxy, "github", token).Code)
	logs := r.logs.String()
	require.Contains(t, logs, "a federated tool's exchange failed", "control: the failures are logged")
	require.Contains(t, logs, "a tool's server was not reached", "control: the failures are logged")
	for _, mark := range []string{toolSecret, subject, token, redirect} {
		assert.NotContains(t, logs, mark)
	}
}
