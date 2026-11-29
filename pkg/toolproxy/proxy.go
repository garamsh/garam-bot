package toolproxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	toolproxy "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// maxIssueBody bounds the issue surface's body: a subject and the identity beside it.
const maxIssueBody = toolproxy.MaxSubjectBytes + 8<<10

// Config is what a Proxy serves under.
type Config struct {
	// Place is the place's bots and their tools' credentials (DECL-1, CALL-3).
	Place Place
	// Keys are the keys the place's issuer credentials are signed with (ISS-1).
	Keys Keys
	// Pods is whether the Pod a credential is bound to is live. Interface 8 does not require the
	// binding, and this implementation does unless PodBindingOff is set: at a cluster it is required,
	// and a place whose credentials name no Pod, as a PC's daemon, sets PodBindingOff and gives no
	// Pods.
	Pods          Pods
	PodBindingOff bool
	// Issuer is the one issuer the proxy serves, compared exactly with a credential's sub (ISS-1): at a
	// cluster, system:serviceaccount:<namespace>:<name> of the connector.
	Issuer string
	// SigningKey signs the tool tokens, a P-256 key. Every replica, and the proxy after a restart, is
	// given the same key, so a token one issued is taken by each (TOKEN-2). PreviousKeys are keys it
	// replaced, whose tokens are still taken.
	SigningKey   *ecdsa.PrivateKey
	PreviousKeys []*ecdsa.PublicKey
	// Roots verify the tools' servers and issuers. Nil is the system's roots.
	Roots *x509.CertPool
	// Own are the place's own ranges, at a cluster its Service and Pod ranges, which the proxy connects
	// to no address of beside toolproxy.RefusedPrefixes. Allowed are addresses it connects to despite
	// both, a tool the place serves on its own network on purpose (SEC-4).
	Own, Allowed []netip.Prefix
	// Now is the proxy's clock. Nil is time.Now.
	Now func() time.Time
	// TokenLife is a tool token's life, at least a second. Zero, or above an hour, is an hour.
	TokenLife time.Duration
	// BotBurst and BotEvery are each bot's limit on the tool surface, IssuerBurst and IssuerEvery the
	// issuer's on the issue surface (LIMIT-1, LIMIT-2). Zero is 120 calls, one back every half second,
	// for a bot, and 600, ten back a second, for the issuer, which renews every tool of every bot.
	BotBurst, IssuerBurst int
	BotEvery, IssuerEvery time.Duration
	// HeaderTimeout is how long a tool's server or issuer may take to begin its answer (CALL-4, FED-1),
	// from the dial on. Zero, or above toolproxy.UpstreamHeaderTimeout, is that bound.
	HeaderTimeout time.Duration
	// Log takes the proxy's failures, never a credential, a token, a subject or a call's content
	// (SEC-1). Nil discards them.
	Log *slog.Logger
}

// Proxy serves both surfaces of interface 8.
type Proxy struct {
	cfg         Config
	tokens      *tokens
	credentials *credentials
	pods        *livePods
	client      *http.Client
	upstream    *httputil.ReverseProxy
	held        held
	bots        *limits
	issuers     *limits
	// control is the dialer's check of each address it connects to (SEC-4).
	control func(network, address string, c syscall.RawConn) error
}

// New returns the Proxy under cfg.
func New(cfg Config) (*Proxy, error) {
	switch {
	case cfg.Place == nil || cfg.Keys == nil || cfg.Issuer == "" || cfg.SigningKey == nil:
		return nil, errors.New("a tool proxy needs its place, the place's keys, its issuer and its signing key")
	case (cfg.Pods == nil) != cfg.PodBindingOff:
		return nil, errors.New("a tool proxy is given the place's Pods, or its Pod binding is off, and not both")
	case cfg.SigningKey.Curve != elliptic.P256():
		return nil, errors.New("the signing key is not a P-256 key, as ES256 signs with")
	case cfg.TokenLife < 0 || cfg.TokenLife > 0 && cfg.TokenLife < time.Second:
		return nil, errors.New("a tool token lives at least a second")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.TokenLife == 0 || cfg.TokenLife > toolproxy.MaxTokenLife {
		cfg.TokenLife = toolproxy.MaxTokenLife
	}
	if cfg.BotBurst <= 0 || cfg.BotEvery <= 0 {
		cfg.BotBurst, cfg.BotEvery = 120, 500*time.Millisecond
	}
	if cfg.IssuerBurst <= 0 || cfg.IssuerEvery <= 0 {
		cfg.IssuerBurst, cfg.IssuerEvery = 600, 100*time.Millisecond
	}
	if cfg.HeaderTimeout <= 0 || cfg.HeaderTimeout > toolproxy.UpstreamHeaderTimeout {
		cfg.HeaderTimeout = toolproxy.UpstreamHeaderTimeout
	}
	control := toolproxy.DialControl(cfg.Own, cfg.Allowed)
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: control}
	transport := upstream{base: &http.Transport{
		// No HTTP proxy, so the address the dialer checks is the one reached (SEC-4).
		Proxy:       nil,
		DialContext: dialer.DialContext, ResponseHeaderTimeout: toolproxy.UpstreamHeaderTimeout,
		TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
		TLSClientConfig: &tls.Config{RootCAs: cfg.Roots, MinVersion: tls.VersionTLS12},
		// The answer's body passes on as the server encoded it.
		DisableCompression: true, ForceAttemptHTTP2: true,
	}, timeout: cfg.HeaderTimeout}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	p := &Proxy{
		cfg:         cfg,
		tokens:      &tokens{signing: cfg.SigningKey, previous: cfg.PreviousKeys},
		credentials: &credentials{keys: cfg.Keys, now: cfg.Now},
		pods:        &livePods{pods: cfg.Pods, now: cfg.Now},
		bots:        &limits{burst: cfg.BotBurst, every: cfg.BotEvery},
		issuers:     &limits{burst: cfg.IssuerBurst, every: cfg.IssuerEvery},
		control:     control,
		client: &http.Client{
			Transport: transport, Timeout: toolproxy.UpstreamHeaderTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	p.upstream = &httputil.ReverseProxy{
		Rewrite:        rewrite,
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: answered,
		ErrorHandler:   p.unreached,
		ErrorLog:       slog.NewLogLogger(cfg.Log.Handler(), slog.LevelWarn),
	}
	return p, nil
}

// IssueSurface serves the issue surface below its own base URL (T-2).
func (p *Proxy) IssueSurface() http.Handler { return p.recovering(http.HandlerFunc(p.issue)) }

// ToolSurface serves the tool surface below its own base URL (T-2).
func (p *Proxy) ToolSurface() http.Handler { return p.recovering(http.HandlerFunc(p.call)) }

// recovering answers a failure of the proxy's own 503, and breaks off an answer already begun (CALL-6).
func (p *Proxy) recovering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &started{ResponseWriter: w}
		defer func() {
			v := recover()
			switch {
			case v == nil:
			case v == http.ErrAbortHandler:
				panic(v)
			case answer.begun:
				p.cfg.Log.Error("the tool proxy failed while it answered", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				panic(http.ErrAbortHandler)
			default:
				p.cfg.Log.Error("the tool proxy failed", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the tool proxy failed")
			}
		}()
		next.ServeHTTP(answer, r)
	})
}

func (p *Proxy) issue(w http.ResponseWriter, r *http.Request) {
	// The order of refusals is ISS-3's.
	if r.URL.EscapedPath() != toolproxy.TokensPath {
		writeError(w, http.StatusNotFound, toolproxy.CodeNotFound, "the issue surface serves no such call")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, toolproxy.CodeInvalid, "POST alone")
		return
	}
	verified, err := p.credentials.verify(r.Context(), toolproxy.BearerToken(r.Header.Get(toolproxy.HeaderAuthorization)))
	if err == nil && verified.issuer != p.cfg.Issuer {
		writeError(w, http.StatusForbidden, toolproxy.CodeForbidden, "the credential names no issuer the proxy serves")
		return
	}
	if err == nil && !p.cfg.PodBindingOff {
		// The Pod is read for the served issuer's credentials alone, whose namespace the place lets the
		// proxy read.
		err = p.pods.check(r.Context(), verified)
	}
	switch {
	case errors.Is(err, errCredential):
		writeError(w, http.StatusUnauthorized, toolproxy.CodeInvalidCredential, "the issuer's credential is refused")
		return
	case err != nil:
		p.cfg.Log.Warn("the issuer's credential could not be checked", "error", err)
		w.Header().Set(toolproxy.HeaderRetryAfter, strconv.Itoa(int(keysRetry/time.Second)))
		writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the issuer's credential cannot be checked now")
		return
	}
	issuer := verified.issuer
	now := p.cfg.Now()
	if !p.issuers.allow(issuer, now) {
		w.Header().Set(toolproxy.HeaderRetryAfter, strconv.Itoa(p.issuers.retryAfter()))
		writeError(w, http.StatusTooManyRequests, toolproxy.CodeTemporarilyUnavailable, "the issuer's limit is reached")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxIssueBody+1))
	var request toolproxy.TokenRequest
	if err == nil && len(body) <= maxIssueBody {
		request, err = toolproxy.ParseTokenRequest(body)
		if err == nil {
			err = request.Check()
		}
	} else if err == nil {
		err = errors.New("the body is too long")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, toolproxy.CodeInvalid, "the body is no TokenRequest this release takes")
		return
	}
	bot := Bot{Namespace: request.Namespace, Name: request.Name, UID: request.UID}
	tool, _, err := p.cfg.Place.Tool(r.Context(), bot, request.Tool)
	switch {
	case errors.Is(err, ErrUnknown):
		writeError(w, http.StatusUnprocessableEntity, toolproxy.CodeUnknownTool, "the place holds no such bot, or it declares no such tool")
		return
	case err != nil:
		p.cfg.Log.Warn("the place's bots could not be read", "namespace", bot.Namespace, "bot", bot.Name, "tool", request.Tool, "error", err)
		writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the place's bots cannot be read now")
		return
	case tool.Mode != ModeSecretRef && tool.Mode != ModeFederated:
		writeError(w, http.StatusUnprocessableEntity, toolproxy.CodeUnsupported, "the tool's mode is not served in this release")
		return
	case heldUnavailable(tool):
		writeError(w, http.StatusUnprocessableEntity, toolproxy.CodeUnsupported, "the tool's server or token URL is not https, or is an IP literal")
		return
	case (request.Subject != "") != (tool.Mode == ModeFederated):
		writeError(w, http.StatusBadRequest, toolproxy.CodeInvalid, "a subject is given for a federated tool alone, and always for one")
		return
	}
	life := p.cfg.TokenLife
	if tool.Mode == ModeFederated {
		got, err := exchange(r.Context(), p.client, tool.Federated, request.Subject)
		if err != nil {
			p.cfg.Log.Warn("a federated tool's exchange failed", "namespace", bot.Namespace, "bot", bot.Name, "tool", tool.Name, "error", err)
			writeError(w, http.StatusBadGateway, toolproxy.CodeExchangeFailed, "the tool's issuer refused or failed the exchange")
			return
		}
		if got.life > 0 {
			life = min(life, got.life)
		}
		p.held.hold(bot.UID, tool.Name, got.token, now.Add(life), now)
	}
	token, err := p.tokens.issue(bot, tool.Name, now, life)
	if err != nil {
		// jose's error names the failure, never the key.
		p.cfg.Log.Error("a tool token could not be signed", "error", err)
		writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the token could not be signed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(toolproxy.ToolToken{Token: token, ExpiresIn: int64(life / time.Second)})
}

func (p *Proxy) call(w http.ResponseWriter, r *http.Request) {
	// The order of refusals is CALL-7's.
	name, below := strings.CutPrefix(r.URL.EscapedPath(), toolproxy.ToolsPath)
	if !below || !toolproxy.IsToolName(name) {
		writeError(w, http.StatusNotFound, toolproxy.CodeNotFound, "the tool surface serves no such call")
		return
	}
	if !slices.Contains(toolproxy.CallMethods, r.Method) {
		writeError(w, http.StatusMethodNotAllowed, toolproxy.CodeInvalid, "POST, GET and DELETE alone")
		return
	}
	now := p.cfg.Now()
	bot, named, err := p.tokens.verify(toolproxy.BearerToken(r.Header.Get(toolproxy.HeaderAuthorization)), now)
	if err != nil {
		w.Header().Set(toolproxy.HeaderAuthenticate, `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, toolproxy.CodeInvalidToken, "the tool token is missing, invalid or expired")
		return
	}
	if named != name {
		writeError(w, http.StatusForbidden, toolproxy.CodeForbidden, "the token is for another tool")
		return
	}
	tool, secret, err := p.cfg.Place.Tool(r.Context(), bot, name)
	switch {
	case errors.Is(err, ErrUnknown):
		writeError(w, http.StatusForbidden, toolproxy.CodeForbidden, "the token's bot no longer declares the tool")
		return
	case err != nil:
		p.cfg.Log.Warn("the place's bots could not be read", "namespace", bot.Namespace, "bot", bot.Name, "tool", name, "error", err)
		writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the place's bots cannot be read now")
		return
	}
	if !p.bots.allow(bot.UID, now) {
		w.Header().Set(toolproxy.HeaderRetryAfter, strconv.Itoa(p.bots.retryAfter()))
		writeError(w, http.StatusTooManyRequests, toolproxy.CodeTemporarilyUnavailable, "the bot's limit is reached")
		return
	}
	if r.ContentLength > toolproxy.MaxRequestBody {
		writeError(w, http.StatusRequestEntityTooLarge, toolproxy.CodeTooLarge, "the body is above 4 MiB")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, toolproxy.MaxRequestBody+1))
	if err != nil {
		// The call broke off while it was sent, so no answer of a status CALL-7 lists is owed: the
		// connection is ended (CALL-6).
		panic(http.ErrAbortHandler)
	}
	if len(body) > toolproxy.MaxRequestBody {
		writeError(w, http.StatusRequestEntityTooLarge, toolproxy.CodeTooLarge, "the body is above 4 MiB")
		return
	}
	credential := p.credential(bot, tool, secret, now)
	if credential == "" || heldUnavailable(tool) {
		writeError(w, http.StatusServiceUnavailable, toolproxy.CodeTemporarilyUnavailable, "the proxy holds no credential for the tool now")
		return
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	if len(body) == 0 {
		r.Body = http.NoBody
	}
	ctx := context.WithValue(r.Context(), forwardKey{}, forward{bot: bot, tool: tool, credential: credential})
	p.upstream.ServeHTTP(w, r.WithContext(ctx))
}

// credential is tool's own credential for bot now: the secretRef token the place answered with it, or
// the exchanged token held for it (CALL-3, FED-2), or "" where there is none.
func (p *Proxy) credential(bot Bot, tool Tool, secret string, now time.Time) string {
	switch tool.Mode {
	case ModeSecretRef:
		return secret
	case ModeFederated:
		token, _ := p.held.token(bot.UID, tool.Name, now)
		return token
	}
	return ""
}

// unreached answers a call whose server answered a redirect, could not be reached, or did not begin
// its answer in time (CALL-4).
func (p *Proxy) unreached(w http.ResponseWriter, r *http.Request, err error) {
	f, _ := r.Context().Value(forwardKey{}).(forward)
	p.cfg.Log.Warn("a tool's server was not reached", "namespace", f.bot.Namespace, "bot", f.bot.Name, "tool", f.tool.Name, "error", err)
	writeError(w, http.StatusBadGateway, toolproxy.CodeBadGateway, "the tool's server answered a redirect or could not be reached")
}

type forwardKey struct{}

// forward is where a call goes, and with which credential.
type forward struct {
	bot        Bot
	tool       Tool
	credential string
}

// rewrite sends a call to its tool's server with none of its headers but ForwardedHeaders, and the
// tool's credential (CALL-3). The call's query is not sent.
func rewrite(pr *httputil.ProxyRequest) {
	f := pr.In.Context().Value(forwardKey{}).(forward)
	server := *f.tool.Server
	pr.Out.URL = &server
	pr.Out.Host = server.Host
	// A call's trailers would reach the server after its body, past the headers CALL-3 lists.
	pr.Out.Trailer = nil
	header := http.Header{}
	for _, name := range toolproxy.ForwardedHeaders {
		if values := pr.In.Header.Values(name); len(values) > 0 {
			header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}
	header.Set(toolproxy.HeaderAuthorization, "Bearer "+f.credential)
	pr.Out.Header = header
}

// errRedirect is a server's redirect, which is neither followed nor passed on (CALL-4).
var errRedirect = errors.New("the tool's server answered a redirect")

// answered refuses a redirect and drops the server's cookies (CALL-3, CALL-4).
func answered(response *http.Response) error {
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return errRedirect
	}
	response.Header.Del("Set-Cookie")
	// A harness that met the server's challenge would start an OAuth discovery at it (CALL-3).
	response.Header.Del("WWW-Authenticate")
	return nil
}

// heldUnavailable reports whether DECL-2 holds tool unavailable: its server, or a federated tool's
// token URL, is missing, not https, or an IP literal.
func heldUnavailable(tool Tool) bool {
	if tool.Server == nil || toolproxy.CheckToolURL(tool.Server.String()) != nil {
		return true
	}
	return tool.Mode == ModeFederated && (tool.Federated.TokenURL == nil || toolproxy.CheckToolURL(tool.Federated.TokenURL.String()) != nil)
}

// started notes whether an answer has begun, so a failure after it is not answered into it.
type started struct {
	http.ResponseWriter
	begun bool
}

func (s *started) WriteHeader(status int) {
	s.begun = true
	s.ResponseWriter.WriteHeader(status)
}

func (s *started) Write(b []byte) (int, error) {
	s.begun = true
	return s.ResponseWriter.Write(b)
}

func (s *started) Flush() {
	s.begun = true
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *started) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func writeError(w http.ResponseWriter, status int, code toolproxy.Code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(toolproxy.ErrorBody{Error: code, Description: description})
}
