package certificate

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

// readHeaderTimeout bounds how long a request's headers take to arrive.
const readHeaderTimeout = 10 * time.Second

// The back-off between failed publishes, doubling from the first to the last.
const (
	firstPublishBackoff = time.Second
	lastPublishBackoff  = time.Minute
)

// Publisher publishes the certificates a client trusts a server by.
type Publisher interface {
	// Publish replaces the published bundle with bundle, PEM.
	Publish(ctx context.Context, bundle []byte) error
}

// Server serves Handler over TLS under a certificate it makes itself and replaces before it expires.
// The certificates are published to Trust, so a client that trusts the published bundle alone trusts
// the server.
type Server struct {
	Handler http.Handler
	// CommonName and DNSNames name the serving certificate.
	CommonName string
	DNSNames   []string
	Trust      Publisher
	Log        *slog.Logger
	// Now, Validity and Propagation are the clock, how long a certificate is valid, and how long a
	// successor is published before it is served, so every client trusts it first.
	Now         func() time.Time
	Validity    time.Duration
	Propagation time.Duration
}

// serving is the certificate answered to every handshake. Its key exists only in this process.
type serving struct {
	mu   sync.Mutex
	cert *tls.Certificate
}

func (s *serving) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cert, nil
}

func (s *serving) set(cert *tls.Certificate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cert = cert
}

// Serve publishes the serving certificate, then answers on listener until ctx ends, replacing the
// certificate before it expires.
func (s Server) Serve(ctx context.Context, listener net.Listener) error {
	current, err := s.issue()
	if err != nil {
		return err
	}
	if err := s.publish(ctx, Bundle(current)); err != nil {
		return nil
	}
	served := &serving{cert: current}
	server := &http.Server{
		Handler:           s.Handler,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: served.get},
		ReadHeaderTimeout: readHeaderTimeout,
		// A failed handshake is most often a client that does not trust the certificate yet.
		ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelWarn),
	}
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error {
		if err := server.ServeTLS(listener, "", ""); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	group.Go(func() error {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), readHeaderTimeout)
		defer cancel()
		return server.Shutdown(shutdown)
	})
	group.Go(func() error { return s.renew(ctx, served, current) })
	return group.Wait()
}

// renew replaces the serving certificate once two thirds of its validity have passed. The successor is
// published beside it first, and served only after Propagation, so a client trusts it before it is
// answered. Until the successor is published, the current certificate is served: a failure never stops
// the server.
func (s Server) renew(ctx context.Context, served *serving, current *tls.Certificate) error {
	for {
		due := current.Leaf.NotAfter.Add(-s.Validity / 3).Sub(s.Now())
		if err := sleep(ctx, due); err != nil {
			return nil
		}
		next, err := s.issue()
		if err != nil {
			// The system's randomness failing is not cured by waiting; the current certificate is kept.
			s.Log.Error("no next serving certificate", "error", err)
			return err
		}
		if err := s.publish(ctx, Bundle(next, current)); err != nil {
			return nil
		}
		if err := sleep(ctx, s.Propagation); err != nil {
			return nil
		}
		served.set(next)
		s.Log.Info("serving certificate replaced", "notAfter", next.Leaf.NotAfter)
		current = next
	}
}

// publish writes bundle to the trust store, again after a back-off until it is written or ctx ends,
// when it answers ctx's error.
func (s Server) publish(ctx context.Context, bundle []byte) error {
	wait := firstPublishBackoff
	for {
		err := s.Trust.Publish(ctx, bundle)
		if err == nil {
			return nil
		}
		s.Log.Warn("the serving certificates were not published; publishing them again", "error", err,
			"wait", wait)
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		wait = min(2*wait, lastPublishBackoff)
	}
}

// issue makes a key and a certificate it signs itself, valid for Validity under DNSNames.
func (s Server) issue() (*tls.Certificate, error) {
	return Issue(s.CommonName, s.DNSNames, s.Now(), s.Validity)
}

// sleep waits d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
