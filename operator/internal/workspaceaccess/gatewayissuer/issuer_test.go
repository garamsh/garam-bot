package gatewayissuer_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
	"github.com/garamsh/garam-bot/api/model-gateway/v1alpha1/gatewayfake"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/gatewayissuer"
)

const (
	connector = "garam-system/garam-connector"
	// gatewayURL is a gateway no test reaches.
	gatewayURL = "https://gateway.invalid"
	// pemCertificate is a PEM certificate block's type.
	pemCertificate = "CERTIFICATE"
	// credentialFile is a credential file no test reads.
	credentialFile = "/run/token"
	// secretCredential is a credential a test looks for where it must not be.
	secretCredential = "credential-of-the-connector"
)

var mira = workspaceaccess.Bot{Namespace: "game-team", Name: "mira"}

// roots stands in for the trust ConfigMap a place's gateway publishes, counting its reads.
type roots struct {
	mu    sync.Mutex
	pem   string
	fail  bool
	reads int
}

func (r *roots) Roots(context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if r.fail {
		return "", errors.New("the API server is unreachable")
	}
	return r.pem, nil
}

func (r *roots) set(bundle string, fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pem, r.fail = bundle, fail
}

func (r *roots) readCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// place is a cluster's model gateway, gatewayfake over TLS, with the credentials it takes and the
// root its certificate is.
type place struct {
	gateway     *gatewayfake.Gateway
	server      *httptest.Server
	credentials *gatewayfake.Credentials
	root        string
}

func newPlace(t *testing.T) *place {
	t.Helper()
	signing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	issuing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	provider := httptest.NewServer(&gatewayfake.Provider{})
	t.Cleanup(provider.Close)
	upstream, err := url.Parse(provider.URL)
	require.NoError(t, err)
	p := &place{credentials: &gatewayfake.Credentials{Key: issuing}}
	p.gateway, err = gatewayfake.New(gatewayfake.Config{
		Upstream: upstream, Key: "sk-test", SigningKey: signing, Credentials: p.credentials, Issuers: []string{connector},
	})
	require.NoError(t, err)
	p.server = httptest.NewTLSServer(p.gateway)
	t.Cleanup(p.server.Close)
	p.root = string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: p.server.Certificate().Raw}))
	return p
}

// credentialFile writes a credential of issuer into a file, as the kubelet projects it, and answers
// the file.
func (p *place) credentialFile(t *testing.T, issuer string) string {
	t.Helper()
	credential, err := p.credentials.Issue(issuer, time.Now(), gatewayfake.CredentialOptions{})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(credential+"\n"), 0o600))
	return file
}

// botOf answers the bot a model call with token is forwarded for, by making one.
func (p *place) botOf(t *testing.T, token string) gateway.TokenRequest {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, p.server.URL+gateway.MessagesPath,
		strings.NewReader(`{"model":"claude-test","max_tokens":1,"messages":[]}`))
	require.NoError(t, err)
	request.Header.Set(gateway.HeaderAuthorization, "Bearer "+token)
	response, err := p.server.Client().Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	forwarded := p.gateway.Requests()
	return forwarded[len(forwarded)-1].Bot
}

func newIssuer(t *testing.T, cfg gatewayissuer.Config) *gatewayissuer.Issuer {
	t.Helper()
	issuer, err := gatewayissuer.New(cfg)
	require.NoError(t, err)
	return issuer
}

func TestIssuer_ObtainsTheBotsModelTokenFromAGatewayItsRootsAloneVerify(t *testing.T) {
	p := newPlace(t)
	trust := &roots{pem: p.root}
	issuer := newIssuer(t, gatewayissuer.Config{
		BaseURL: p.server.URL, CredentialFile: p.credentialFile(t, connector), Roots: trust,
	})

	token, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
	require.NoError(t, err)
	assert.LessOrEqual(t, token.ExpiresIn, int64(3600))
	assert.Equal(t, gateway.TokenRequest{Namespace: "game-team", Name: "mira", UID: "mira-uid"}, p.botOf(t, token.Token),
		"the token names the Bot the issuer asked for")

	other, err := certificate.Issue("another", []string{"127.0.0.1"}, time.Now(), time.Hour)
	require.NoError(t, err)
	stranger := newIssuer(t, gatewayissuer.Config{
		BaseURL: p.server.URL, CredentialFile: p.credentialFile(t, connector),
		Roots: &roots{pem: string(certificate.Bundle(other))},
	})
	issued := len(p.gateway.Requests())
	_, err = stranger.ModelToken(context.Background(), mira, "mira-uid")
	assert.ErrorContains(t, err, "certificate", "a gateway another root's certificate does not verify")
	assert.Len(t, p.gateway.Requests(), issued)
}

func TestIssuer_ReadsItsCredentialForEachCall(t *testing.T) {
	p := newPlace(t)
	file := p.credentialFile(t, connector)
	issuer := newIssuer(t, gatewayissuer.Config{BaseURL: p.server.URL, CredentialFile: file, Roots: &roots{pem: p.root}})
	_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
	require.NoError(t, err, "control: the connector's credential")

	another, err := os.ReadFile(p.credentialFile(t, "garam-system/another"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, another, 0o600))
	_, err = issuer.ModelToken(context.Background(), mira, "mira-uid")
	assert.ErrorContains(t, err, "403", "the credential the file holds now, another issuer's, is refused")
}

func TestIssuer_FollowsNoRedirectWithItsCredential(t *testing.T) {
	var reached sync.Map
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached.Store("authorization", r.Header.Get(gateway.HeaderAuthorization))
	}))
	t.Cleanup(elsewhere.Close)
	redirecting := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+gateway.TokensPath, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	root := string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: redirecting.Certificate().Raw}))
	p := newPlace(t)
	issuer := newIssuer(t, gatewayissuer.Config{
		BaseURL: redirecting.URL, CredentialFile: p.credentialFile(t, connector), Roots: &roots{pem: root},
	})

	_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
	assert.ErrorContains(t, err, "307")
	_, followed := reached.Load("authorization")
	assert.False(t, followed, "the redirect was followed with the credential")
}

func TestIssuer_RefusesAnAnswerOfNoTokenOrOneLivingPastAnHour(t *testing.T) {
	for name, answer := range map[string]string{
		"past an hour": `{"token":"t","expiresIn":3601}`,
		"no token":     `{"token":"","expiresIn":60}`,
		"no life":      `{"token":"t","expiresIn":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(answer))
			}))
			t.Cleanup(server.Close)
			root := string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: server.Certificate().Raw}))
			issuer := newIssuer(t, gatewayissuer.Config{
				BaseURL: server.URL, CredentialFile: newPlace(t).credentialFile(t, connector), Roots: &roots{pem: root},
			})
			_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
			assert.Error(t, err)
		})
	}
}

func TestIssuer_AnswersTheGatewaysPublishedRootsAsTheModelsTrustReadAgainAfterAWhile(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	trust := &roots{}
	issuer := newIssuer(t, gatewayissuer.Config{
		BaseURL: gatewayURL, CredentialFile: credentialFile, Roots: trust, Now: clock,
	})

	assert.False(t, issuer.Available(context.Background()), "a gateway that has published no root has none to issue from")
	root, err := certificate.Issue("gateway", []string{"gateway.invalid"}, now, time.Hour)
	require.NoError(t, err)
	trust.set(string(certificate.Bundle(root)), false)
	assert.False(t, issuer.Available(context.Background()), "within 30 seconds, the roots are not read again")
	reads := trust.readCount()
	now = now.Add(30 * time.Second)
	assert.True(t, issuer.Available(context.Background()), "the published root, read again")
	assert.Equal(t, reads+1, trust.readCount())
	answered, err := issuer.Trust(context.Background())
	require.NoError(t, err)
	assert.Equal(t, string(certificate.Bundle(root)), answered)

	trust.set("", true)
	now = now.Add(30 * time.Second)
	answered, err = issuer.Trust(context.Background())
	require.NoError(t, err, "roots read less than five minutes ago are answered while they cannot be read again")
	assert.Equal(t, string(certificate.Bundle(root)), answered)
	reads = trust.readCount()
	_, err = issuer.Trust(context.Background())
	require.NoError(t, err)
	assert.True(t, issuer.Available(context.Background()))
	assert.Equal(t, reads, trust.readCount(), "a failed read is not tried again within 30 seconds")
	now = now.Add(5*time.Minute - 30*time.Second)
	_, err = issuer.Trust(context.Background())
	assert.Error(t, err, "roots five minutes old that cannot be read again are no trust")
	assert.True(t, issuer.Available(context.Background()), "a failed read is no absent gateway")
	trust.set(string(certificate.Bundle(root)), false)
	now = now.Add(30 * time.Second)
	_, err = issuer.Trust(context.Background())
	assert.NoError(t, err, "control: the roots read again")

	system := newIssuer(t, gatewayissuer.Config{BaseURL: gatewayURL, CredentialFile: credentialFile})
	answered, err = system.Trust(context.Background())
	require.NoError(t, err)
	assert.Empty(t, answered, "a gateway the system roots verify answers no trust")
	assert.True(t, system.Available(context.Background()))
}

// answering is an issue surface over TLS that answers each call with answer, and the issuer that
// calls it, with timeout.
func answering(t *testing.T, timeout time.Duration, answer http.HandlerFunc) *gatewayissuer.Issuer {
	t.Helper()
	server := httptest.NewTLSServer(answer)
	t.Cleanup(server.Close)
	root := string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: server.Certificate().Raw}))
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(secretCredential), 0o600))
	return newIssuer(t, gatewayissuer.Config{
		BaseURL: server.URL, CredentialFile: file, Roots: &roots{pem: root}, Timeout: timeout,
	})
}

func TestIssuer_CarriesNeitherItsCredentialNorTheGatewaysDescriptionInItsError(t *testing.T) {
	issuer := answering(t, 0, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(gateway.ErrorBody{Error: "invalid_credential", Description: "marker-of-the-gateway"})
	})
	_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
	require.ErrorContains(t, err, `401 "invalid_credential"`)
	assert.NotContains(t, err.Error(), "marker-of-the-gateway")
	assert.NotContains(t, err.Error(), secretCredential)
}

func TestIssuer_GivesUpOnAGatewayThatStallsPastItsTimeout(t *testing.T) {
	stalled := make(chan struct{})
	issuer := answering(t, 50*time.Millisecond, func(http.ResponseWriter, *http.Request) { <-stalled })
	// Registered after the server's Close, so it runs first and lets the handler end.
	t.Cleanup(func() { close(stalled) })
	// The caller's own deadline ends the call should the issuer's not, so the test fails rather than hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	began := time.Now()
	_, err := issuer.ModelToken(ctx, mira, "mira-uid")
	assert.Error(t, err)
	assert.Less(t, time.Since(began), time.Second, "the call outlived its 50 ms timeout")
}

func TestIssuer_RefusesAnAnswerAbove16KiB(t *testing.T) {
	for name, padding := range map[string]int{"16 KiB": 16<<10 - 40, "17 KiB": 17 << 10} {
		t.Run(name, func(t *testing.T) {
			issuer := answering(t, 0, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"token":"t","expiresIn":60,"x":"` + strings.Repeat("a", padding) + `"}`))
			})
			_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
			if padding > 16<<10 {
				assert.ErrorContains(t, err, "could not be read")
			} else {
				assert.NoError(t, err, "control: an answer within the bound")
			}
		})
	}
}

func TestIssuer_CarriesTheGatewaysRetryAfter(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			issuer := answering(t, 0, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(gateway.HeaderRetryAfter, "7")
				w.WriteHeader(status)
			})
			_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
			later, ok := errors.AsType[workspaceaccess.RetryError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, 7*time.Second, later.Wait)
		})
	}
	issuer := answering(t, 0, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	_, err := issuer.ModelToken(context.Background(), mira, "mira-uid")
	_, ok := errors.AsType[workspaceaccess.RetryError](err)
	assert.False(t, ok, "control: a refusal naming no wait")
}

// proxyChild marks the test binary run by TestIssuer_ReachesItsGatewayPastTheEnvironmentsProxy.
const proxyChild = "GATEWAYISSUER_PROXY_CHILD"

func TestIssuer_ReachesItsGatewayPastTheEnvironmentsProxy(t *testing.T) {
	if os.Getenv(proxyChild) != "" {
		// The environment's proxy is read once a process, so the child alone carries it.
		file := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(file, []byte(secretCredential), 0o600))
		issuer := newIssuer(t, gatewayissuer.Config{BaseURL: gatewayURL, CredentialFile: file})
		_, _ = issuer.ModelToken(context.Background(), mira, "mira-uid")
		return
	}
	var seen sync.Map
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Host, true)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), proxyChild+"=1", "HTTPS_PROXY="+proxy.URL, "https_proxy="+proxy.URL,
		"NO_PROXY=", "no_proxy=")
	out, err := child.CombinedOutput()
	require.NoError(t, err, "%s", out)
	_, proxied := seen.Load("gateway.invalid:443")
	assert.False(t, proxied, "the issuer reached its gateway through the environment's proxy")
}

func TestNew_RefusesAGatewayNotServedOverHTTPS(t *testing.T) {
	for _, base := range []string{"http://gateway.invalid", "https://user:secret@gateway.invalid", "https://gateway.invalid?x=1", ""} {
		_, err := gatewayissuer.New(gatewayissuer.Config{BaseURL: base, CredentialFile: credentialFile})
		assert.Error(t, err, base)
	}
	_, err := gatewayissuer.New(gatewayissuer.Config{BaseURL: "https://gateway.invalid/base"})
	assert.Error(t, err, "no credential file")
	_, err = gatewayissuer.New(gatewayissuer.Config{BaseURL: "https://gateway.invalid/base", CredentialFile: credentialFile})
	assert.NoError(t, err, "control")
}
