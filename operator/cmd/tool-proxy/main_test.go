package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/toolproxy"
	toolkube "github.com/garamsh/garam-bot/operator/internal/toolproxy/kube"
)

func parsed(t *testing.T, args ...string) options {
	t.Helper()
	var o options
	flags := flag.NewFlagSet("tool-proxy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	o.register(flags)
	require.NoError(t, flags.Parse(args))
	return o
}

// whole are the arguments the proxy needs beside its defaults.
var whole = []string{
	"--namespace=garam-tool-proxy", "--credentials-namespace=garam-tool-credentials",
	"--issuer=garam-system/garam-connector", "--own-ranges=10.96.0.0/12",
}

// without is whole without the argument of the flag named name.
func without(name string) []string {
	var args []string
	for _, arg := range whole {
		if !strings.HasPrefix(arg, name+"=") {
			args = append(args, arg)
		}
	}
	return args
}

func TestOptions_RefuseAProxyWithoutWhatItNeedsOrWithItsSurfacesOrNamespacesTogether(t *testing.T) {
	require.NoError(t, parsed(t, whole...).check(), "control: the defaults with what the proxy needs")
	for name, args := range map[string][]string{
		"no namespace":                     without("--namespace"),
		"no credentials' namespace":        without("--credentials-namespace"),
		"no issuer":                        without("--issuer"),
		"no own ranges":                    without("--own-ranges"),
		"the credentials in its namespace": append(slices.Clone(whole), "--credentials-namespace=garam-tool-proxy"),
		"an issuer of no account":          append(slices.Clone(whole), "--issuer=garam-connector"),
		"an issuer ending in /":            append(slices.Clone(whole), "--issuer=garam-system/"),
		"one address for both":             append(slices.Clone(whole), "--listen-address=:8443", "--issue-address=:8443"),
		"no issue address":                 append(slices.Clone(whole), "--issue-address="),
		"no API server requests a second":  append(slices.Clone(whole), "--kube-qps=0"),
		"no API server requests at once":   append(slices.Clone(whole), "--kube-burst=0"),
	} {
		assert.Error(t, parsed(t, args...).check(), name)
	}
}

func TestPrefixes_TakeCommaSeparatedCIDRsAndRefuseAnythingElse(t *testing.T) {
	o := parsed(t, "--own-ranges=10.96.0.0/12, 10.244.0.0/16", "--allowed-ranges=203.0.113.7/32")
	assert.Equal(t, prefixes{netip.MustParsePrefix("10.96.0.0/12"), netip.MustParsePrefix("10.244.0.0/16")}, o.own)
	assert.Equal(t, prefixes{netip.MustParsePrefix("203.0.113.7/32")}, o.allowed)
	assert.Equal(t, "10.96.0.0/12,10.244.0.0/16", o.own.String())
	var p prefixes
	for _, raw := range []string{"10.96.0.0", "not-a-cidr", "10.0.0.0/33"} {
		assert.Error(t, p.Set(raw), raw)
	}
	require.NoError(t, p.Set("10.96.0.1/12"))
	assert.Equal(t, netip.MustParsePrefix("10.96.0.0/12"), p[0], "a CIDR is held masked")
}

func TestIssuerSubject_IsTheSubOfTheServiceAccountsTokens(t *testing.T) {
	assert.Equal(t, "system:serviceaccount:garam-system:garam-connector", issuerSubject("garam-system/garam-connector"))
}

// pending is the serving pair for localhost, not yet trusted while pending is set.
type pending struct {
	get     func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	pending *atomic.Bool
}

func (p pending) Pending() (time.Duration, bool) { return time.Second, p.pending.Load() }

func (p pending) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return p.get(hello)
}

// served is a serving pair for localhost, and a client that trusts it alone.
func served(t *testing.T) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), *http.Client) {
	t.Helper()
	issued, err := certificate.Issue("tool-proxy", []string{"localhost"}, time.Now(), time.Hour)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certificate.Bundle(issued)))
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return issued, nil },
		&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: roots, ServerName: "localhost", MinVersion: tls.VersionTLS12,
		}}}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return listener
}

func TestBuild_AssemblesTheProxyOverTheCredentialsNamespaceAndTheIssuersAccount(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	o := parsed(t, append(slices.Clone(whole), "--allowed-ranges=203.0.113.7/32")...)
	get, _ := served(t)
	built, err := build(o, deps{
		kube: fake.NewClientset(), signingKey: key, serving: pending{get, &atomic.Bool{}},
		listener: listen(t), issueListener: listen(t), log: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("10.96.0.0/12")}, built.config.Own)
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")}, built.config.Allowed)
	assert.Equal(t, "system:serviceaccount:garam-system:garam-connector", built.config.Issuer)
	pods, ok := built.config.Pods.(toolproxy.Pods)
	require.True(t, ok, "the proxy's Pods are %T", built.config.Pods)
	assert.Equal(t, "garam-connector", pods.ServiceAccount, "a Pod is taken as the issuer's account's alone")
	place, ok := built.config.Place.(toolkube.ToolSecrets)
	require.True(t, ok, "the proxy's place is %T", built.config.Place)
	assert.Equal(t, "garam-tool-credentials", place.Namespace, "the Bots are read where the tool Secrets are")
	assert.Same(t, key, built.config.SigningKey)
}

// answered is the status and error code of a POST to the issue surface's one call at listener.
func answered(t *testing.T, client *http.Client, listener net.Listener) (int, interface8.Code) {
	t.Helper()
	response, err := client.Post("https://"+listener.Addr().String()+interface8.TokensPath, "application/json", nil)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	var body interface8.ErrorBody
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	return response.StatusCode, body.Error
}

func TestBuild_ServesEachSurfaceOnItsOwnListenerAnd503WhileItsPairIsNotYetTrusted(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	get, client := served(t)
	untrusted := &atomic.Bool{}
	tools, issues := listen(t), listen(t)
	built, err := build(parsed(t, whole...), deps{
		kube: fake.NewClientset(), signingKey: key, serving: pending{get, untrusted},
		listener: tools, issueListener: issues, log: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- built.serve(ctx) }()

	status, code := answered(t, client, issues)
	assert.Equal(t, http.StatusUnauthorized, status,
		"the issue listener serves the issue surface, which refuses a missing credential")
	assert.Equal(t, interface8.CodeInvalidCredential, code)
	status, code = answered(t, client, tools)
	assert.Equal(t, http.StatusNotFound, status, "the tool listener serves the tool surface, which has no such call")
	assert.Equal(t, interface8.CodeNotFound, code)

	untrusted.Store(true)
	for name, listener := range map[string]net.Listener{"the tool surface": tools, "the issue surface": issues} {
		status, code = answered(t, client, listener)
		assert.Equal(t, http.StatusServiceUnavailable, status, name)
		assert.Equal(t, interface8.CodeTemporarilyUnavailable, code, name)
	}
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled, "the proxy ends with its context")
}

func TestServe_ReturnsOnceBothSurfacesHaveShutDown(t *testing.T) {
	get, client := served(t)
	began, release, finished := make(chan struct{}), make(chan struct{}), &atomic.Bool{}
	issues := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(began)
		<-release
		finished.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	tools, issue := listen(t), listen(t)
	done := make(chan error, 1)
	go func() {
		done <- serve(context.Background(), tools, issue, http.NotFoundHandler(), issues, get, slog.New(slog.DiscardHandler))
	}()
	called := make(chan error, 1)
	go func() {
		response, err := client.Post("https://"+issue.Addr().String()+interface8.TokensPath, "application/json", nil)
		if err == nil {
			_ = response.Body.Close()
		}
		called <- err
	}()
	<-began
	require.NoError(t, tools.Close(), "the tool surface's listener ends")
	// The call is let go well after serve would have returned, had it not waited for the issue surface.
	time.AfterFunc(200*time.Millisecond, func() { close(release) })
	assert.Error(t, <-done, "the proxy ends with the tool surface's listener")
	assert.True(t, finished.Load(), "serve returned while the issue surface still held a call")
	assert.NoError(t, <-called, "the issue surface's call is answered as it shuts down")
}

func TestOptions_BudgetACopyOfTheRestConfigByTheirFlags(t *testing.T) {
	base := &rest.Config{Host: "https://kubernetes.default.svc"}
	budgeted := parsed(t, append(slices.Clone(whole), "--kube-qps=7", "--kube-burst=9")...).budgeted(base)
	assert.Equal(t, float32(7), budgeted.QPS)
	assert.Equal(t, 9, budgeted.Burst)
	assert.Equal(t, base.Host, budgeted.Host, "the rest of the config is kept")
	assert.Zero(t, base.QPS, "the config given is left as it was")
	defaults := parsed(t, whole...).budgeted(base)
	assert.Equal(t, float32(50), defaults.QPS, "the default budget, the connector's own")
	assert.Equal(t, 100, defaults.Burst)
}
