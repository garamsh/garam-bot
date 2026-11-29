package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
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
		"the credentials in its namespace": append(slices.Clone(whole), "--credentials-namespace=garam-tool-proxy"),
		"an issuer of no account":          append(slices.Clone(whole), "--issuer=garam-connector"),
		"an issuer ending in /":            append(slices.Clone(whole), "--issuer=garam-system/"),
		"one address for both":             append(slices.Clone(whole), "--listen-address=:8443", "--issue-address=:8443"),
		"no issue address":                 append(slices.Clone(whole), "--issue-address="),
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
