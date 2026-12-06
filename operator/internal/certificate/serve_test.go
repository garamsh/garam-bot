package certificate_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

// publisher stands in for the trust store: every bundle published, in order.
type publisher struct {
	mu      sync.Mutex
	bundles [][]byte
}

func (p *publisher) Publish(_ context.Context, bundle []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bundles = append(p.bundles, bundle)
	return nil
}

func (p *publisher) published() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte(nil), p.bundles...)
}

func startServer(t *testing.T, validity, propagation time.Duration) (*publisher, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	trust := &publisher{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- certificate.Server{
			Handler:    http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
			CommonName: "test", DNSNames: []string{"localhost"}, Trust: trust, Log: slog.New(slog.DiscardHandler),
			Now: time.Now, Validity: validity, Propagation: propagation,
		}.Serve(ctx, listener)
	}()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	require.Eventually(t, func() bool { return len(trust.published()) > 0 }, 5*time.Second, 10*time.Millisecond)
	return trust, listener.Addr().String()
}

// answeredWith is the DER of the certificate the server answers a handshake with.
func answeredWith(t *testing.T, address string) []byte {
	t.Helper()
	// The certificate is read, not trusted, so the handshake verifies nothing.
	conn, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}) //nolint:gosec
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	return conn.ConnectionState().PeerCertificates[0].Raw
}

func TestServer_IsTrustedByThePublishedBundleAlone(t *testing.T) {
	trust, address := startServer(t, time.Hour, time.Minute)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(trust.published()[0]))
	client := func(roots *x509.CertPool) *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: roots, ServerName: "localhost", MinVersion: tls.VersionTLS13,
		}}}
	}

	response, err := client(roots).Get("https://" + address)
	require.NoError(t, err)
	_ = response.Body.Close()
	assert.Equal(t, http.StatusNoContent, response.StatusCode)

	_, err = client(x509.NewCertPool()).Get("https://" + address)
	assert.ErrorContains(t, err, "certificate", "a client trusting nothing published is refused")
}

func TestServer_PublishesTheNextCertificateBeforeItServesIt(t *testing.T) {
	const validity, propagation = 3 * time.Second, time.Second
	trust, address := startServer(t, validity, propagation)
	current := answeredWith(t, address)

	require.Eventually(t, func() bool { return len(trust.published()) == 2 }, validity, 20*time.Millisecond)
	assert.True(t, bytes.Contains(trust.published()[1], trust.published()[0]),
		"the next bundle holds the certificate served beside the next")
	assert.Equal(t, current, answeredWith(t, address), "the next certificate is not served before it propagated")

	assert.Eventually(t, func() bool { return !bytes.Equal(current, answeredWith(t, address)) }, 2*propagation,
		20*time.Millisecond, "the next certificate is served once it propagated")
}
