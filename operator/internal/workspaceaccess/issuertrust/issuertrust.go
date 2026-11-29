// Package issuertrust is what the workspace access domain's issuers share: the roots a place's service
// publishes, read again once a while and kept through a passing failure, and a client that verifies the
// service against those roots alone and follows no redirect, so the connector's credential reaches that
// service alone.
package issuertrust

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// rootsFresh is how long the service's roots are used before they are read again. A service
	// publishes a new root an hour and ten minutes before it serves it, so the connector answers it with
	// most of that hour left.
	rootsFresh = 30 * time.Second
	// rootsStale is how long the roots last read are answered while they cannot be read again: well
	// within the hour and ten minutes a service publishes a new root before it serves it.
	rootsStale = 5 * time.Minute
	// maxRetry bounds the wait a service's Retry-After is answered with.
	maxRetry = time.Hour
)

// Roots reads the roots a place's service publishes, PEM, and "" while it has published none.
type Roots interface {
	Roots(ctx context.Context) (string, error)
}

// Config is what a Trust is built from.
type Config struct {
	// Service names the service in errors and the log: "model gateway", "tool proxy".
	Service string
	// Roots, where set, are the roots the service's certificate is verified against, alone. Nil, the
	// system's roots verify it.
	Roots Roots
	// Now is the clock. Log takes the warning that the roots are answered stale.
	Now func() time.Time
	Log *slog.Logger
}

// Trust is a service's roots, as last read, and the client verifying the service against them.
type Trust struct {
	cfg Config

	mu      sync.Mutex
	roots   string
	readAt  time.Time
	triedAt time.Time
	failed  error
	client  *http.Client
	trusted string
}

// New returns the Trust under cfg.
func New(cfg Config) *Trust {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Trust{cfg: cfg}
}

// Published answers whether the service verifies by roots of its own, as the place's Roots name.
func (t *Trust) Published() bool { return t.cfg.Roots != nil }

// Roots answers the service's roots, read again once rootsFresh has passed, and "" where the system's
// roots verify it. Where that read fails, the roots last read are answered for rootsStale after it,
// and the read is not tried again within rootsFresh, so a passing failure of the API server refuses no
// call.
func (t *Trust) Roots(ctx context.Context) (string, error) {
	if t.cfg.Roots == nil {
		return "", nil
	}
	now := t.cfg.Now()
	t.mu.Lock()
	roots, readAt, triedAt, failed := t.roots, t.readAt, t.triedAt, t.failed
	t.mu.Unlock()
	if triedAt.IsZero() || now.Sub(triedAt) >= rootsFresh {
		read, err := t.cfg.Roots.Roots(ctx)
		t.mu.Lock()
		t.triedAt, t.failed = now, err
		if err == nil {
			t.roots, t.readAt = read, now
		}
		t.mu.Unlock()
		if err == nil {
			return read, nil
		}
		failed = err
		t.cfg.Log.Warn("the "+t.cfg.Service+"'s roots could not be read", "error", err)
	}
	switch {
	case failed == nil:
		return roots, nil
	case !readAt.IsZero() && now.Sub(readAt) < rootsStale:
		return roots, nil
	default:
		return "", fmt.Errorf("read the %s's roots: %w", t.cfg.Service, failed)
	}
}

// Client answers the client a call is made with: one verifying the service against its roots as read
// now, where the Trust has them, made again when they change.
func (t *Trust) Client(ctx context.Context) (*http.Client, error) {
	var roots *x509.CertPool
	trusted := ""
	if t.cfg.Roots != nil {
		read, err := t.Roots(ctx)
		if err != nil {
			return nil, err
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(read)) {
			return nil, errors.New("the " + t.cfg.Service + " has published no root")
		}
		trusted = read
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil && t.trusted == trusted {
		return t.client, nil
	}
	if t.client != nil {
		t.client.CloseIdleConnections()
	}
	t.client = &http.Client{
		Transport: &http.Transport{
			// The environment's proxy, which reaches garam, is not the way to the place's service.
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.trusted = trusted
	return t.client, nil
}

// RetryAfter answers the wait a refusal's Retry-After names in seconds, bounded by an hour.
func RetryAfter(response *http.Response, header string) (time.Duration, bool) {
	seconds, err := strconv.Atoi(response.Header.Get(header))
	if err != nil || seconds < 0 {
		return 0, false
	}
	return min(time.Duration(seconds)*time.Second, maxRetry), true
}
