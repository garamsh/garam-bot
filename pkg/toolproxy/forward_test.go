package toolproxy_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	toolproxyapi "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// served is a rig whose bot's tools are served by one TLS server of the test's, and whose tool surface
// is served over HTTP, so what passes on the wire is what a test sees.
type served struct {
	*rig
	// base is the tools' server, https://localhost:<port>.
	base string
	// surface is the proxy's tool surface, and client a client of it.
	surface string
	client  *http.Client
}

// serveTools serves mux as the server of the rig's tools: github, a secretRef tool at /mcp, and deploy,
// a federated tool at /mcp whose token URL, at /token, names a user.
func serveTools(t *testing.T, mux *http.ServeMux, change func(*toolproxy.Config)) *served {
	t.Helper()
	certificate, roots := localhost(t)
	server := httptest.NewUnstartedServer(mux)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	// HTTP/2, as the transport attempts it with every server that offers it.
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	base := "https://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	place := &memoryPlace{}
	r := newRig(t, nil, func(c *toolproxy.Config) {
		c.Place, c.Roots = place, roots
		if change != nil {
			change(c)
		}
	})
	r.place = place
	place.set(r.bot, map[string]toolproxy.Tool{
		"github": {Name: "github", Server: mustURL(t, base+"/mcp"), Mode: toolproxy.ModeSecretRef},
		"deploy": {Name: "deploy", Server: mustURL(t, base+"/mcp"), Mode: toolproxy.ModeFederated,
			Federated: toolproxy.Federated{TokenURL: mustURL(t, "https://user:password@"+strings.TrimPrefix(base, "https://")+"/token"), Audience: "unit.example.com"}},
	})
	place.setSecret(r.bot.UID, "github", toolSecret)
	front := httptest.NewServer(r.proxy.ToolSurface())
	t.Cleanup(front.Close)
	return &served{rig: r, base: base, surface: front.URL, client: front.Client()}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}

// send sends request to the tool surface's tool with a token of it, and answers the answer, its body
// read whole.
func (s *served) send(request *http.Request, tool string) (*http.Response, string) {
	s.t.Helper()
	request.URL = mustURL(s.t, s.surface+toolproxyapi.ToolsPath+tool)
	request.Header.Set("Authorization", "Bearer "+s.token(tool))
	response, err := s.client.Do(request)
	require.NoError(s.t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(s.t, err)
	require.NoError(s.t, response.Body.Close())
	return response, string(body)
}

func newRequest(t *testing.T, body io.Reader) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, "http://unset.invalid", body)
	require.NoError(t, err)
	return request
}

func TestProxy_SendsNoTrailerOfACallToTheServer(t *testing.T) {
	got := make(chan http.Header, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		got <- r.Trailer.Clone()
		_, _ = io.WriteString(w, "{}")
	})
	s := serveTools(t, mux, nil)
	// A body of unknown length, so the trailer is sent after it.
	request := newRequest(t, io.MultiReader(strings.NewReader(`{"jsonrpc":"2.0",`), strings.NewReader(`"id":1}`)))
	request.ContentLength = -1
	request.Trailer = http.Header{"X-Late": {"late"}}
	response, _ := s.send(request, "github")
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Empty(t, (<-got).Values("X-Late"), "a call's trailer reached the server past CALL-3's headers")
}

func TestProxy_PassesOnNoInterimAnswerOfTheServer(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "session=server")
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://elsewhere.example/.well-known"`)
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		for name := range w.Header() {
			w.Header().Del(name)
		}
		_, _ = io.WriteString(w, "{}")
	})
	s := serveTools(t, mux, nil)
	var interim []textproto.MIMEHeader
	request := newRequest(t, strings.NewReader("{}"))
	request = request.WithContext(httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		Got1xxResponse: func(_ int, header textproto.MIMEHeader) error {
			interim = append(interim, header)
			return nil
		},
	}))
	response, body := s.send(request, "github")
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "{}", body)
	assert.Empty(t, interim, "an interim answer of the server reached the harness, with headers CALL-3 drops")
}

func TestProxy_PassesOnNoTrailerOfTheServersAnswer(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "Set-Cookie, X-Late")
		_, _ = io.WriteString(w, "{}")
		w.Header().Set("Set-Cookie", "session=server")
		w.Header().Set("X-Late", "late")
		w.Header().Set(http.TrailerPrefix+"WWW-Authenticate", "Bearer")
	})
	s := serveTools(t, mux, nil)
	response, body := s.send(newRequest(t, strings.NewReader("{}")), "github")
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "{}", body)
	assert.Empty(t, response.Trailer, "the server's trailers reached the harness")
	assert.Empty(t, response.Header.Values("Trailer"), "the server's Trailer header reached the harness")
}

func TestProxy_SendsTheServersHostAndNotTheCalls(t *testing.T) {
	got := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		got <- r.Host
		_, _ = io.WriteString(w, "{}")
	})
	s := serveTools(t, mux, nil)
	request := newRequest(t, strings.NewReader("{}"))
	request.Host = "elsewhere.example"
	response, _ := s.send(request, "github")
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, strings.TrimPrefix(s.base, "https://"), <-got)
}

func TestProxy_RefusesEveryRedirectOfTheServerAndPassesOnA400(t *testing.T) {
	mux := http.NewServeMux()
	for _, status := range []int{http.StatusMultipleChoices, http.StatusPermanentRedirect, 399, http.StatusBadRequest} {
		mux.HandleFunc("/"+strconv.Itoa(status), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://elsewhere.example/")
			w.WriteHeader(status)
		})
	}
	s := serveTools(t, mux, nil)
	for status, want := range map[int]int{
		http.StatusMultipleChoices: http.StatusBadGateway, http.StatusPermanentRedirect: http.StatusBadGateway,
		399: http.StatusBadGateway, http.StatusBadRequest: http.StatusBadRequest,
	} {
		name := "status-" + strconv.Itoa(status)
		s.place.add(s.bot.UID, toolproxy.Tool{Name: name, Server: mustURL(t, s.base+"/"+strconv.Itoa(status)), Mode: toolproxy.ModeSecretRef})
		s.place.setSecret(s.bot.UID, name, toolSecret)
		answer := call(s.proxy, name, s.token(name))
		assert.Equal(t, want, answer.Code, "a server's %d", status)
	}
}

// exchanging answers the token URL's exchange with a token living expiresIn seconds, and records the
// Authorization header it was sent.
func exchanging(expiresIn int64, authorization *atomic.Value) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		authorization.Store(r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "exchanged", "token_type": "Bearer", "expires_in": expiresIn})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") })
	return mux
}

func TestProxy_HoldsAnExchangedTokenForTheLifeOfTheToolTokenCappedAtAnHour(t *testing.T) {
	now := time.Now()
	for expiresIn, life := range map[int64]time.Duration{
		60: time.Minute,
		// Multiplied into nanoseconds before it is capped, it wraps to under a second.
		18446744074: time.Hour,
	} {
		var authorization atomic.Value
		s := serveTools(t, exchanging(expiresIn, &authorization), func(c *toolproxy.Config) {
			c.Now = func() time.Time { return now }
		})
		answer := s.issue("deploy", subject)
		require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		var token toolproxyapi.ToolToken
		require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &token))
		assert.Equal(t, int64(life/time.Second), token.ExpiresIn, "expires_in %d", expiresIn)
		assert.Equal(t, now.Add(life), toolproxy.HeldUntil(s.proxy, s.bot.UID, "deploy"), "expires_in %d", expiresIn)
		assert.Empty(t, authorization.Load(), "the token URL's user was sent to the issuer (FED-1)")
	}
}

func TestProxy_DialsNoAddressOfThePlacesOwnRangesUnlessItIsAllowed(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("8.8.8.0/24")}
	for name, want := range map[string]struct {
		own, allowed []netip.Prefix
		refused      bool
	}{
		"of its own ranges":      {own: own, refused: true},
		"allowed":                {own: own, allowed: []netip.Prefix{netip.MustParsePrefix("8.8.8.8/32")}},
		"control: no own ranges": {},
	} {
		r := newRig(t, nil, func(c *toolproxy.Config) { c.Own, c.Allowed = want.own, want.allowed })
		err := toolproxy.Control(r.proxy)("tcp4", "8.8.8.8:443", nil)
		assert.Equal(t, want.refused, err != nil, "%s: %v", name, err)
	}
}

func TestProxy_LimitsEachBotByItsUID(t *testing.T) {
	r := newRig(t, nil, func(c *toolproxy.Config) { c.BotBurst, c.BotEvery = 1, time.Hour })
	first := r.bot
	tools := map[string]toolproxy.Tool{"github": r.place.tools[first.UID]["github"]}
	tokens := map[string]string{}
	for _, bot := range []toolproxy.Bot{
		first,
		// Of the first's name, in another namespace.
		{Namespace: "other", Name: first.Name, UID: "uid-2"},
		// The first recreated: of its namespace and name, of another UID.
		{Namespace: first.Namespace, Name: first.Name, UID: "uid-3"},
	} {
		if bot.UID != first.UID {
			r.place.set(bot, tools)
			r.place.setSecret(bot.UID, "github", toolSecret)
		}
		r.bot = bot
		tokens[bot.UID] = r.token("github")
		assert.Equal(t, http.StatusOK, call(r.proxy, "github", tokens[bot.UID]).Code, "the first call of %s", bot.UID)
	}
	assert.Equal(t, http.StatusTooManyRequests, call(r.proxy, "github", tokens[first.UID]).Code, "control: the first bot's second call")
}

// breaksWriting is a connection that breaks once the answer's body is written into it.
type breaksWriting struct {
	*httptest.ResponseRecorder
	statuses []int
}

func (b *breaksWriting) WriteHeader(status int) {
	b.statuses = append(b.statuses, status)
	b.ResponseRecorder.WriteHeader(status)
}

func (b *breaksWriting) Write([]byte) (int, error) { panic("the connection broke") }

// serving answers what ServeHTTP panicked with, nil where it returned.
func serving(h http.Handler, w http.ResponseWriter, request *http.Request) (panicked any) {
	defer func() { panicked = recover() }()
	h.ServeHTTP(w, request)
	return nil
}

func TestProxy_BreaksOffAnAnswerItFailedInAfterItBegan(t *testing.T) {
	r := newRig(t, nil, nil)
	request := httptest.NewRequest(http.MethodPost, toolproxyapi.ToolsPath+"github", strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer "+r.token("github"))
	w := &breaksWriting{ResponseRecorder: httptest.NewRecorder()}
	assert.Equal(t, http.ErrAbortHandler, serving(r.proxy.ToolSurface(), w, request), "the connection is not broken off (CALL-6)")
	assert.Equal(t, []int{http.StatusOK}, w.statuses, "a 503 was answered into the answer begun")
}

// breaksReading is a call's body that breaks after its first bytes.
type breaksReading struct{ read bool }

func (b *breaksReading) Read(p []byte) (int, error) {
	if b.read {
		return 0, errors.New("the connection broke")
	}
	b.read = true
	return copy(p, `{"jsonrpc":`), nil
}

func TestProxy_BreaksOffACallWhoseBodyBreaksOffWhileItIsSent(t *testing.T) {
	r := newRig(t, nil, nil)
	request := httptest.NewRequest(http.MethodPost, toolproxyapi.ToolsPath+"github", &breaksReading{})
	request.Header.Set("Authorization", "Bearer "+r.token("github"))
	answer := httptest.NewRecorder()
	assert.Equal(t, http.ErrAbortHandler, serving(r.proxy.ToolSurface(), answer, request), "a status is answered into a call that broke off")
}

// Header deadlines: the server is given headerTimeout to begin its answer.
const headerTimeout = 300 * time.Millisecond

// stalled is a server at the rig's place that takes connections and, once each has handshaken where
// handshake holds, reads nothing more and answers nothing, until the test ends.
func stalled(t *testing.T, certificate tls.Certificate, handshake bool) string {
	t.Helper()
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
				// A small window, so a call's body fills it and its sending stalls.
				_ = conn.(*net.TCPConn).SetReadBuffer(1024)
				if handshake {
					_ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}).Handshake()
				}
				<-done
			}()
		}
	}()
	return "https://localhost:" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port) + "/mcp"
}

func TestProxy_BreaksOffAServerThatDoesNotBeginItsAnswerInTime(t *testing.T) {
	defer toolproxy.SetHeaderTimeout(headerTimeout)()
	certificate, roots := localhost(t)
	for name, at := range map[string]struct {
		server string
		body   int
	}{
		"a TLS handshake that stalls":   {server: stalled(t, certificate, false), body: 2},
		"a body the server never reads": {server: stalled(t, certificate, true), body: toolproxyapi.MaxRequestBody},
	} {
		r := newRig(t, nil, func(c *toolproxy.Config) { c.Roots = roots })
		r.place.add(r.bot.UID, toolproxy.Tool{Name: "stalled", Server: mustURL(t, at.server), Mode: toolproxy.ModeSecretRef})
		r.place.setSecret(r.bot.UID, "stalled", toolSecret)
		request := httptest.NewRequest(http.MethodPost, toolproxyapi.ToolsPath+"stalled", bytes.NewReader(bytes.Repeat([]byte("{}"), at.body/2)))
		request.Header.Set("Authorization", "Bearer "+r.token("stalled"))
		answer := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.proxy.ToolSurface().ServeHTTP(answer, request)
		}()
		select {
		case <-done:
			assert.Equal(t, http.StatusBadGateway, answer.Code, name)
		case <-time.After(5 * time.Second):
			// The call ends once the test does and the stalled server's connections close.
			t.Errorf("%s: the server was not broken off at the header deadline", name)
		}
	}
}

func TestProxy_LetsAnAnswerBegunInTimeTakeLongerThanTheHeaderDeadline(t *testing.T) {
	defer toolproxy.SetHeaderTimeout(headerTimeout)()
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(3 * headerTimeout)
		_, _ = io.WriteString(w, "the rest")
	})
	s := serveTools(t, mux, nil)
	response, body := s.send(newRequest(t, strings.NewReader("{}")), "github")
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "the rest", body, "an answer begun in time was cut at the header deadline")
}

func TestProxy_EndsTheServersCallWhenTheHarnessHangsUp(t *testing.T) {
	began, ended, quit := make(chan struct{}), make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(_ http.ResponseWriter, r *http.Request) {
		// The body is read whole, so the server sees the connection close.
		_, _ = io.ReadAll(r.Body)
		close(began)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-quit:
		}
	})
	s := serveTools(t, mux, nil)
	t.Cleanup(func() { close(quit) })
	ctx, cancel := context.WithCancel(context.Background())
	request := newRequest(t, strings.NewReader("{}")).WithContext(ctx)
	request.URL = mustURL(t, s.surface+toolproxyapi.ToolsPath+"github")
	request.Header.Set("Authorization", "Bearer "+s.token("github"))
	go func() {
		<-began
		cancel()
	}()
	_, err := s.client.Do(request)
	require.Error(t, err)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the server's call went on after the harness hung up")
	}
}
