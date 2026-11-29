package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"

	botkube "github.com/garamsh/garam-bot/operator/internal/bottoken/kube"
	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/modelgateway"
)

func validOptions(t *testing.T, key string) options {
	t.Helper()
	file := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(file, []byte(key), 0o600))
	return options{
		service: "garam-model-gateway", upstream: "https://api.anthropic.com", providerKeyFile: file,
		issuer: "garam-system/garam-connector", namespace: "garam-system",
	}
}

func TestConfigOf_ReadsTheProviderKeyOnceTrimmed(t *testing.T) {
	cfg, _, err := configOf(validOptions(t, "  sk-organization-own\n"), func(modelgateway.Usage) {})
	require.NoError(t, err)
	assert.Equal(t, "sk-organization-own", cfg.Key.Current())
	assert.Equal(t, "https://api.anthropic.com", cfg.Upstream.String())
	assert.Equal(t, "garam-system/garam-connector", cfg.Issuer)
}

func TestConfigOf_TakesAnIssuerOfAnotherNamespaceThanTheGateways(t *testing.T) {
	o := validOptions(t, "sk-organization-own")
	o.namespace, o.issuer = "garam-model-gateway", "garam-system/garam-connector"
	cfg, _, err := configOf(o, func(modelgateway.Usage) {})
	require.NoError(t, err, "the chart runs the gateway in a namespace of its own, apart from the connector's")
	assert.Equal(t, "garam-system/garam-connector", cfg.Issuer)
}

func TestConfigOf_RefusesToStartWithoutWhatTheGatewayNeeds(t *testing.T) {
	for name, change := range map[string]func(*options){
		"no service":                  func(o *options) { o.service = "" },
		"no key file":                 func(o *options) { o.providerKeyFile = "" },
		"a key file not there":        func(o *options) { o.providerKeyFile = filepath.Join(t.TempDir(), "absent") },
		"no issuer":                   func(o *options) { o.issuer = "" },
		"no namespace":                func(o *options) { o.namespace = "" },
		"an issuer of no namespace":   func(o *options) { o.issuer = "garam-connector" },
		"an issuer of an empty name":  func(o *options) { o.issuer = "garam-system/" },
		"an issuer of two separators": func(o *options) { o.issuer = "garam-system/garam/connector" },
		"an http upstream":            func(o *options) { o.upstream = "http://api.anthropic.com" },
		"credentials in the url":      func(o *options) { o.upstream = "https://user:secret@api.anthropic.com" },
		"a key of no header value": func(o *options) {
			require.NoError(t, os.WriteFile(o.providerKeyFile, []byte("sk-one\nsk-two"), 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := validOptions(t, "sk-organization-own")
			change(&o)
			_, _, err := configOf(o, func(modelgateway.Usage) {})
			assert.Error(t, err)
		})
	}
	_, _, err := configOf(validOptions(t, " \n"), func(modelgateway.Usage) {})
	assert.Error(t, err, "an empty key file is taken: a gateway with no key serves no model call")
}

func TestRecordUsage_LogsAndCountsTheBotTheModelAndEachCount(t *testing.T) {
	var out bytes.Buffer
	registry := prometheus.NewRegistry()
	metrics, err := modelgateway.NewMetrics(registry)
	require.NoError(t, err)
	record := recordUsage(slog.New(slog.NewJSONHandler(&out, nil)), metrics)
	record(modelgateway.Usage{
		Bot: gateway.TokenRequest{Namespace: "ns", Name: "reviewer", UID: "4f1c"}, Model: "claude-test", Status: 200,
		InputTokens: 11, OutputTokens: 7, CacheCreationInputTokens: 3, CacheReadInputTokens: 5,
	})
	var line map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &line))
	for name, want := range map[string]any{
		"namespace": "ns", "bot": "reviewer", "uid": "4f1c", "model": "claude-test", "status": 200.0,
		"inputTokens": 11.0, "outputTokens": 7.0, "cacheCreationInputTokens": 3.0, "cacheReadInputTokens": 5.0,
	} {
		assert.Equal(t, want, line[name], "%s", name)
	}
	count, err := testutil.GatherAndCount(registry, "garam_model_gateway_calls_total", "garam_model_gateway_tokens_total")
	require.NoError(t, err)
	assert.Equal(t, 5, count, "the call is counted once, and each of its four kinds of tokens")
}

// TestAPIServerKeys_ReadsTheIssuerAndItsKeysFromTheAPIServersDiscovery runs the adapter over a client
// of an API server that answers the two documents interface 6 reads them from.
func TestAPIServerKeys_ReadsTheIssuerAndItsKeysFromTheAPIServersDiscovery(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "ES256", Use: "sig"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer": "https://kubernetes.default.svc", "jwks_uri": "https://kubernetes.default.svc/openid/v1/jwks",
			})
		case "/openid/v1/jwks":
			_ = json.NewEncoder(w).Encode(set)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	require.NoError(t, err)
	read, err := apiServerKeys{botkube.Keys{Kube: kube}}.Keys(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://kubernetes.default.svc", read.URL)
	assert.NotEmpty(t, read.Keys.Key("k"), "the API server's key is not read")
}

// named answers each surface with its own name, so a call shows which one served it.
type named struct{}

func (named) ServeHTTP(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("both")) }

func (named) ModelSurface() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("model")) })
}

func (named) IssueSurface() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("issue")) })
}

// served is a serving pair for localhost, and a client that trusts it alone.
func served(t *testing.T) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), *http.Client) {
	t.Helper()
	issued, err := certificate.Issue("gateway", []string{"localhost"}, time.Now(), time.Hour)
	require.NoError(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(issued.PrivateKey)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), certificate.Bundle(issued), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))
	reloader, err := certificate.NewReloader(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certificate.Bundle(issued)))
	return reloader.GetCertificate, &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, ServerName: "localhost", MinVersion: tls.VersionTLS12,
	}}}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return listener
}

func TestServe_ServesTheIssueSurfaceApartWhereItHasAListenerOfItsOwn(t *testing.T) {
	get, client := served(t)
	answer := func(listener net.Listener) string {
		response, err := client.Get("https://" + listener.Addr().String() + "/")
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		return string(body)
	}
	log := slog.New(slog.DiscardHandler)

	ctx, cancel := context.WithCancel(context.Background())
	model, issue := listen(t), listen(t)
	done := make(chan error, 1)
	go func() { done <- serve(ctx, model, issue, named{}, get, log) }()
	assert.Equal(t, "model", answer(model), "the model listener serves the model surface alone")
	assert.Equal(t, "issue", answer(issue), "the issue listener serves the issue surface alone")
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled, "the gateway ends with its context")

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	both := listen(t)
	go func() { done <- serve(ctx, both, nil, named{}, get, log) }()
	assert.Equal(t, "both", answer(both), "control: with no issue listener, one listener serves both surfaces")
}

// slow is named, whose issue surface holds each call until release is closed.
type slow struct {
	named
	began, release chan struct{}
	finished       *atomic.Bool
}

func (s slow) IssueSurface() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(s.began)
		<-s.release
		s.finished.Store(true)
		_, _ = w.Write([]byte("issue"))
	})
}

func TestServe_ReturnsOnceBothSurfacesHaveShutDown(t *testing.T) {
	get, client := served(t)
	held := slow{began: make(chan struct{}), release: make(chan struct{}), finished: &atomic.Bool{}}
	model, issue := listen(t), listen(t)
	done := make(chan error, 1)
	go func() { done <- serve(context.Background(), model, issue, held, get, slog.New(slog.DiscardHandler)) }()
	answered := make(chan error, 1)
	go func() {
		response, err := client.Get("https://" + issue.Addr().String() + "/")
		if err == nil {
			_ = response.Body.Close()
		}
		answered <- err
	}()
	<-held.began
	require.NoError(t, model.Close(), "the model surface's listener ends")
	// The call is let go well after serve would have returned, had it not waited for the issue surface.
	time.AfterFunc(200*time.Millisecond, func() { close(held.release) })
	assert.Error(t, <-done, "the gateway ends with the model surface's listener")
	assert.True(t, held.finished.Load(), "serve returned while the issue surface still held a call")
	assert.NoError(t, <-answered, "the issue surface's call is answered as it shuts down")
}
