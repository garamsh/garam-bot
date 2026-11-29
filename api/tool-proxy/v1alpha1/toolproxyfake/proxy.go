// Package toolproxyfake is interface 8's reference tool proxy: it issues and checks its own tool
// tokens, holds its place's bots in memory, exchanges a federated tool's subject at the tool's issuer,
// and forwards each tool call to the tool's server with the tool's own credential.
package toolproxyfake

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// Config is what a Proxy serves under.
type Config struct {
	// Place is the bots the proxy serves (DECL-1).
	Place *Place
	// Roots verify the tools' servers and issuers. Nil is the system's roots.
	Roots *x509.CertPool
	// SigningKey signs the tool tokens. A proxy made again with the same key accepts the secretRef
	// tokens the earlier one issued (TOKEN-2).
	SigningKey *ecdsa.PrivateKey
	// Credentials checks an issuer's credential, and Issuers are the issuers it serves (ISS-1).
	Credentials *Credentials
	Issuers     []string
	// Now is the proxy's clock. Nil is time.Now.
	Now func() time.Time
	// TokenLife is a tool token's life. Zero is v1alpha1.MaxTokenLife.
	TokenLife time.Duration
	// BotBurst and BotEvery are each bot's limit on the tool surface, IssuerBurst and IssuerEvery each
	// issuer's on the issue surface (LIMIT-1, LIMIT-2). Zero is 60 calls, one back a second.
	BotBurst, IssuerBurst int
	BotEvery, IssuerEvery time.Duration
	// Own are the place's own ranges SEC-4 refuses beside v1alpha1.RefusedPrefixes, and Allowed the
	// addresses it lets the proxy connect to despite them.
	Own, Allowed []netip.Prefix
	// HeaderTimeout is how long a tool's server or issuer may take to begin its answer, from the
	// connection's start on (CALL-4). Zero, or above v1alpha1.UpstreamHeaderTimeout, is that.
	HeaderTimeout time.Duration
}

// Proxy serves both surfaces of interface 8.
type Proxy struct {
	cfg      Config
	client   *http.Client
	upstream *httputil.ReverseProxy

	mu sync.Mutex
	// held is each federated tool's exchanged token, by bot UID and tool (FED-2). A reference's run is
	// short, so its entries are never purged; a production proxy drops the expired ones.
	held map[[2]string]heldToken
	// The limiters, one per bot and per issuer. A reference's run is short, so they are never dropped.
	bots, issuers map[string]*rate.Limiter
}

type heldToken struct {
	token   string
	expires time.Time
}

// New returns the Proxy under cfg.
func New(cfg Config) (*Proxy, error) {
	if cfg.Place == nil || cfg.SigningKey == nil || cfg.Credentials == nil {
		return nil, errors.New("a proxy needs its place, its signing key and its issuers' credentials")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.TokenLife <= 0 || cfg.TokenLife > v1alpha1.MaxTokenLife {
		cfg.TokenLife = v1alpha1.MaxTokenLife
	}
	if cfg.BotBurst <= 0 {
		cfg.BotBurst, cfg.BotEvery = 60, time.Second
	}
	if cfg.IssuerBurst <= 0 {
		cfg.IssuerBurst, cfg.IssuerEvery = 60, time.Second
	}
	if cfg.HeaderTimeout <= 0 || cfg.HeaderTimeout > v1alpha1.UpstreamHeaderTimeout {
		cfg.HeaderTimeout = v1alpha1.UpstreamHeaderTimeout
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, Control: v1alpha1.DialControl(cfg.Own, cfg.Allowed)}
	transport := &http.Transport{
		// No HTTP proxy, so the address SEC-4 checks is the one reached.
		Proxy:           nil,
		DialContext:     dialer.DialContext,
		TLSClientConfig: &tls.Config{RootCAs: cfg.Roots, MinVersion: tls.VersionTLS12},
		// The answer's body passes on as the server encoded it.
		DisableCompression: true,
	}
	carrier := bounded{base: transport, timeout: cfg.HeaderTimeout}
	p := &Proxy{
		cfg: cfg, held: map[[2]string]heldToken{},
		bots: map[string]*rate.Limiter{}, issuers: map[string]*rate.Limiter{},
		client: &http.Client{
			Transport: carrier, Timeout: v1alpha1.UpstreamHeaderTimeout,
			// A redirect of a tool's issuer is answered, never followed (FED-1).
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	p.upstream = &httputil.ReverseProxy{
		Rewrite:        rewrite,
		Transport:      carrier,
		FlushInterval:  -1,
		ModifyResponse: answered,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeError(w, http.StatusBadGateway, v1alpha1.CodeBadGateway, "the tool's server answered a redirect or could not be reached")
		},
	}
	return p, nil
}

// IssueSurface serves the issue surface below its own base URL (T-2).
func (p *Proxy) IssueSurface() http.Handler { return recovering(http.HandlerFunc(p.issue)) }

// ToolSurface serves the tool surface below its own base URL (T-2).
func (p *Proxy) ToolSurface() http.Handler { return recovering(http.HandlerFunc(p.call)) }

// recovering answers a failure of the proxy's own 503, and breaks off an answer already begun (CALL-6).
func recovering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := &started{ResponseWriter: w}
		defer func() {
			v := recover()
			switch {
			case v == nil:
			case v == http.ErrAbortHandler || answer.begun:
				panic(http.ErrAbortHandler)
			default:
				writeError(w, http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "the proxy failed")
			}
		}()
		next.ServeHTTP(answer, r)
	})
}

func (p *Proxy) issue(w http.ResponseWriter, r *http.Request) {
	// The order of refusals is ISS-3's.
	if r.URL.EscapedPath() != v1alpha1.TokensPath {
		writeError(w, http.StatusNotFound, v1alpha1.CodeNotFound, "the issue surface serves no such call")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, v1alpha1.CodeInvalid, "POST alone")
		return
	}
	now := p.cfg.Now()
	issuer, err := p.cfg.Credentials.Verify(v1alpha1.BearerToken(r.Header.Get(v1alpha1.HeaderAuthorization)), now)
	if err != nil {
		writeError(w, http.StatusUnauthorized, v1alpha1.CodeInvalidCredential, err.Error())
		return
	}
	if !slices.Contains(p.cfg.Issuers, issuer) {
		writeError(w, http.StatusForbidden, v1alpha1.CodeForbidden, "the credential names no issuer the proxy serves")
		return
	}
	if !p.allow(p.issuers, issuer, p.cfg.IssuerBurst, p.cfg.IssuerEvery) {
		w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(retryAfter(p.cfg.IssuerEvery)))
		writeError(w, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "the issuer's limit is reached")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, v1alpha1.MaxSubjectBytes+8<<10))
	var request v1alpha1.TokenRequest
	if err == nil {
		request, err = v1alpha1.ParseTokenRequest(body)
	}
	if err == nil {
		err = request.Check()
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "the body is no TokenRequest this release takes")
		return
	}
	tool, declared := p.cfg.Place.tool(request.Namespace, request.Name, request.UID, request.Tool)
	federated := tool.Federated != nil
	switch {
	case !declared:
		writeError(w, http.StatusUnprocessableEntity, v1alpha1.CodeUnknownTool, "the place holds no such bot, or it declares no such tool")
		return
	case !tool.Secret && !federated:
		writeError(w, http.StatusUnprocessableEntity, v1alpha1.CodeUnsupported, "the garam mode is not served in this release")
		return
	case heldUnavailable(tool):
		writeError(w, http.StatusUnprocessableEntity, v1alpha1.CodeUnsupported, "the tool's server or token URL is not https, or is an IP literal")
		return
	case (request.Subject != "") != federated:
		writeError(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "a subject is given for a federated tool alone, and always for one")
		return
	}
	life := p.cfg.TokenLife
	if federated {
		exchanged, expiresIn, err := p.exchange(r.Context(), *tool.Federated, request.Subject)
		if err != nil {
			writeError(w, http.StatusBadGateway, v1alpha1.CodeExchangeFailed, "the tool's issuer refused or failed the exchange")
			return
		}
		if expiresIn > 0 {
			life = min(life, time.Duration(min(expiresIn, int64(v1alpha1.MaxTokenLife/time.Second)))*time.Second)
		}
		p.mu.Lock()
		p.held[[2]string{request.UID, request.Tool}] = heldToken{token: exchanged, expires: now.Add(life)}
		p.mu.Unlock()
	}
	request.Subject = ""
	token, err := issueToken(p.cfg.SigningKey, request, now, life)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "the token could not be signed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v1alpha1.ToolToken{Token: token, ExpiresIn: int64(life / time.Second)})
}

// exchange exchanges subject at f's issuer, as RFC 8693 states (FED-1), and answers the exchanged
// token and its expires_in, 0 where none is given.
func (p *Proxy) exchange(ctx context.Context, f Federated, subject string) (string, int64, error) {
	form := url.Values{
		"grant_type": {v1alpha1.GrantTypeTokenExchange}, "subject_token": {subject},
		"subject_token_type": {v1alpha1.TokenTypeJWT}, "audience": {f.Audience},
		"requested_token_type": {v1alpha1.TokenTypeAccessToken},
	}
	if f.Scope != "" {
		form.Set("scope", f.Scope)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := p.client.Do(request)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", 0, errors.New("the issuer refused the exchange")
	}
	var answer v1alpha1.ExchangeAnswer
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&answer); err != nil ||
		answer.AccessToken == "" || !strings.EqualFold(answer.TokenType, "Bearer") || answer.ExpiresIn < 0 {
		return "", 0, errors.New("the issuer's answer is no Bearer token")
	}
	return answer.AccessToken, answer.ExpiresIn, nil
}

func (p *Proxy) call(w http.ResponseWriter, r *http.Request) {
	// The order of refusals is CALL-7's.
	name, below := strings.CutPrefix(r.URL.EscapedPath(), v1alpha1.ToolsPath)
	if !below || !v1alpha1.IsToolName(name) {
		writeError(w, http.StatusNotFound, v1alpha1.CodeNotFound, "the tool surface serves no such call")
		return
	}
	if !slices.Contains(v1alpha1.CallMethods, r.Method) {
		writeError(w, http.StatusMethodNotAllowed, v1alpha1.CodeInvalid, "POST, GET and DELETE alone")
		return
	}
	now := p.cfg.Now()
	claims, err := verifyToken(p.cfg.SigningKey, v1alpha1.BearerToken(r.Header.Get(v1alpha1.HeaderAuthorization)), now)
	if err != nil {
		w.Header().Set(v1alpha1.HeaderAuthenticate, `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, v1alpha1.CodeInvalidToken, "the tool token is missing, invalid or expired")
		return
	}
	tool, declared := p.cfg.Place.tool(claims.Namespace, claims.Name, claims.Subject, claims.Tool)
	if claims.Tool != name || !declared {
		writeError(w, http.StatusForbidden, v1alpha1.CodeForbidden, "the token is for another tool, or its bot no longer declares it")
		return
	}
	if !p.allow(p.bots, claims.Subject, p.cfg.BotBurst, p.cfg.BotEvery) {
		w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(retryAfter(p.cfg.BotEvery)))
		writeError(w, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "the bot's limit is reached")
		return
	}
	if r.ContentLength > v1alpha1.MaxRequestBody {
		writeError(w, http.StatusRequestEntityTooLarge, v1alpha1.CodeTooLarge, "the body is above 4 MiB")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, v1alpha1.MaxRequestBody+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "the body could not be read")
		return
	}
	if len(body) > v1alpha1.MaxRequestBody {
		writeError(w, http.StatusRequestEntityTooLarge, v1alpha1.CodeTooLarge, "the body is above 4 MiB")
		return
	}
	credential, ok := p.credential(tool, claims.Subject, now)
	server, err := url.Parse(tool.Server)
	if !ok || err != nil || heldUnavailable(tool) {
		writeError(w, http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "the proxy holds no credential for the tool now")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	if len(body) == 0 {
		r.Body = http.NoBody
	}
	ctx := context.WithValue(r.Context(), forwardKey{}, forward{server: server, credential: credential})
	p.upstream.ServeHTTP(w, r.WithContext(ctx))
}

// credential is the tool's own credential for the bot uid names: the secretRef token the place holds
// now, or the exchanged token held for it (CALL-3, FED-2).
func (p *Proxy) credential(tool Tool, uid string, now time.Time) (string, bool) {
	switch {
	case tool.Secret:
		return p.cfg.Place.secret(uid, tool.Name)
	case tool.Federated != nil:
		p.mu.Lock()
		defer p.mu.Unlock()
		held, ok := p.held[[2]string{uid, tool.Name}]
		return held.token, ok && now.Before(held.expires)
	}
	return "", false
}

type forwardKey struct{}

// forward is where a call goes, and with which credential.
type forward struct {
	server     *url.URL
	credential string
}

// rewrite forwards a call to its tool's server with none of its headers but ForwardedHeaders, and the
// tool's credential (CALL-3).
func rewrite(pr *httputil.ProxyRequest) {
	f := pr.In.Context().Value(forwardKey{}).(forward)
	out := *f.server
	pr.Out.URL = &out
	pr.Out.Host = f.server.Host
	pr.Out.Trailer = nil
	header := http.Header{}
	for _, name := range v1alpha1.ForwardedHeaders {
		if values := pr.In.Header.Values(name); len(values) > 0 {
			header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}
	header.Set(v1alpha1.HeaderAuthorization, "Bearer "+f.credential)
	pr.Out.Header = header
}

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

// heldUnavailable reports whether DECL-2 holds tool unavailable: its server or token URL is not https,
// or is an IP literal.
func heldUnavailable(tool Tool) bool {
	if v1alpha1.CheckToolURL(tool.Server) != nil {
		return true
	}
	return tool.Federated != nil && v1alpha1.CheckToolURL(tool.Federated.TokenURL) != nil
}

func (p *Proxy) allow(limiters map[string]*rate.Limiter, key string, burst int, every time.Duration) bool {
	p.mu.Lock()
	limiter, ok := limiters[key]
	if !ok {
		limiter = rate.NewLimiter(rate.Every(every), burst)
		limiters[key] = limiter
	}
	p.mu.Unlock()
	return limiter.AllowN(p.cfg.Now(), 1)
}

func retryAfter(every time.Duration) int {
	return max(1, int((every+time.Second-1)/time.Second))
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

func writeError(w http.ResponseWriter, status int, code v1alpha1.Code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v1alpha1.ErrorBody{Error: code, Description: description})
}

// bounded carries a call to a tool's server or issuer on a context of its own, which holds the call's
// cancellation and none of its values, so httputil's 1xx trace never relays an answer's 103 (CALL-3). A
// server that has not begun its answer within timeout of the call, the dial, the TLS handshake and the
// sending of the body included, is broken off (CALL-4), and an answer is passed on with no trailers.
type bounded struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (b bounded) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(r.Context(), cancel)
	deadline := time.AfterFunc(b.timeout, cancel)
	response, err := b.base.RoundTrip(r.WithContext(ctx))
	deadline.Stop()
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	answer := *response
	answer.Trailer = nil
	answer.Header = response.Header.Clone()
	answer.Header.Del("Trailer")
	answer.Body = &endsWith{ReadCloser: response.Body, end: func() { stop(); cancel() }}
	return &answer, nil
}

// endsWith calls end once its body is closed.
type endsWith struct {
	io.ReadCloser
	once sync.Once
	end  func()
}

func (e *endsWith) Close() error {
	err := e.ReadCloser.Close()
	e.once.Do(e.end)
	return err
}
