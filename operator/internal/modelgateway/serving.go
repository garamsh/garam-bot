package modelgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

const (
	// defaultServingValidity is how long a serving certificate is valid. A successor is made once two
	// thirds of it have passed.
	defaultServingValidity = 90 * 24 * time.Hour
	// defaultServingOverlap is how long a successor is published before it is served: interface 7's
	// TrustOverlap, the hour a place answers a new root beside the old before it is served (TRUST-1),
	// and the minutes the connector's read and a replica's next pass take.
	defaultServingOverlap = access.TrustOverlap + 10*time.Minute
	// defaultServingEvery is how often each replica reads the shared state again.
	defaultServingEvery = time.Minute
	// maxServingPasses bounds the passes made at once, each after a write that changed the state.
	maxServingPasses = 4
	// servingName is the serving certificate's common name.
	servingName = "garam-model-gateway"
)

// ErrServingChanged is a write of the serving state refused because another replica wrote it after
// this one read it.
var ErrServingChanged = errors.New("another replica wrote the serving state after this one read it")

// Pair is a certificate and its key, each PEM. A Pair of no certificate is none.
type Pair struct {
	Certificate []byte
	Key         []byte
}

// ServingState is the serving certificate every replica serves, shared so that each is trusted by the
// same roots.
type ServingState struct {
	// Current is the pair served now.
	Current Pair
	// Next is the pair that will be served once it has been published for the overlap, and
	// NextPublished when it was first published, zero until it is.
	Next          Pair
	NextPublished time.Time
	// Previous is the certificate served before Current, PEM, kept published so that a replica that
	// has not read the state since is still trusted.
	Previous []byte
}

// ServingStore holds the serving state every replica shares.
type ServingStore interface {
	// Read answers the state and the version it was read at.
	Read(ctx context.Context) (ServingState, string, error)
	// Write replaces the state read at version with state, or answers ErrServingChanged where another
	// replica wrote it since.
	Write(ctx context.Context, state ServingState, version string) error
}

// TrustStore publishes the roots the gateway's serving certificates are verified against, which the
// connector answers its workspaces as their model's trust (interface 7's TRUST-1).
type TrustStore interface {
	// Publish replaces the published bundle with bundle, PEM.
	Publish(ctx context.Context, bundle []byte) error
}

// ServingConfig is what a Serving is built from.
type ServingConfig struct {
	Store ServingStore
	Trust TrustStore
	// DNSNames are the names the serving certificate is issued for.
	DNSNames []string
	// Validity, Overlap and Every default to 90 days, interface 7's TrustOverlap and ten minutes, and a
	// minute. Now defaults to the clock, and Log discards.
	Validity time.Duration
	Overlap  time.Duration
	Every    time.Duration
	Now      func() time.Time
	Log      *slog.Logger
}

// Serving is the gateway's serving certificate: one pair every replica serves, made by the first that
// finds none, and replaced by a successor that is published, beside it, for the overlap before any
// replica serves it. Its key is held in the store, read by the gateway alone.
type Serving struct {
	cfg    ServingConfig
	served atomic.Pointer[tls.Certificate]
}

// NewServing returns a Serving under cfg, which serves nothing until Load.
func NewServing(cfg ServingConfig) (*Serving, error) {
	switch {
	case cfg.Store == nil || cfg.Trust == nil:
		return nil, errors.New("the serving certificate needs its store and its trust store")
	case len(cfg.DNSNames) == 0:
		return nil, errors.New("the serving certificate needs the names it is issued for")
	}
	if cfg.Validity <= 0 {
		cfg.Validity = defaultServingValidity
	}
	if cfg.Overlap <= 0 {
		cfg.Overlap = defaultServingOverlap
	}
	if cfg.Every <= 0 {
		cfg.Every = defaultServingEvery
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Serving{cfg: cfg}, nil
}

// GetCertificate is tls.Config's GetCertificate: the pair the shared state last held as current.
func (s *Serving) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	served := s.served.Load()
	if served == nil {
		return nil, errors.New("no serving certificate is loaded")
	}
	return served, nil
}

// Load reads the shared state until a certificate is served, making the first where there is none,
// and answers ctx's error where it ends first.
func (s *Serving) Load(ctx context.Context) error {
	wait := time.Second
	for {
		err := s.Update(ctx)
		if s.served.Load() != nil {
			return nil
		}
		s.cfg.Log.Warn("no serving certificate yet; reading the shared state again", "error", err, "wait", wait)
		if err := sleepFor(ctx, wait); err != nil {
			return err
		}
		wait = min(2*wait, s.cfg.Every)
	}
}

// Run reads the shared state every Every until ctx ends, publishing, making and serving the pairs it
// holds. A failure keeps the pair served.
func (s *Serving) Run(ctx context.Context) {
	tick := time.NewTicker(s.cfg.Every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.Update(ctx); err != nil {
				s.cfg.Log.Warn("the serving certificate was not brought up to date", "error", err)
			}
		}
	}
}

// Update brings the serving certificate up to date with the shared state, making passes until one
// writes nothing, at most maxServingPasses. Run calls it every Every.
func (s *Serving) Update(ctx context.Context) error {
	for range maxServingPasses {
		wrote, err := s.pass(ctx)
		if !wrote && !errors.Is(err, ErrServingChanged) {
			return err
		}
	}
	return nil
}

// pass reads the shared state, serves its current pair, publishes the bundle of its certificates, and
// takes the one step the state is due: a current pair where none is held or it has expired, a successor
// once two thirds of the current's validity have passed, the time the successor was first published,
// or the successor served once it has been published for the overlap. It answers whether it wrote.
func (s *Serving) pass(ctx context.Context) (bool, error) {
	state, version, err := s.cfg.Store.Read(ctx)
	if err != nil {
		return false, err
	}
	now := s.cfg.Now()
	current, err := parsePair(state.Current)
	if err != nil || current == nil || !now.Before(current.Leaf.NotAfter) {
		// A pair that is gone, broken or expired is replaced at once: no client can be served by it.
		issued, err := s.issue()
		if err != nil {
			return false, err
		}
		return s.write(ctx, ServingState{Current: pairOf(issued)}, version, issued)
	}
	s.served.Store(current)
	next, err := parsePair(state.Next)
	if err != nil {
		s.cfg.Log.Warn("the successor serving certificate does not load; it is made again", "error", err)
		state.Next, state.NextPublished, next = Pair{}, time.Time{}, nil
	}
	if err := s.cfg.Trust.Publish(ctx, bundleOf(state.Previous, current, next)); err != nil {
		return false, fmt.Errorf("publish the serving certificates: %w", err)
	}
	switch {
	case next != nil && state.NextPublished.IsZero():
		state.NextPublished = now
		return s.write(ctx, state, version, current)
	case next != nil && !now.Before(state.NextPublished.Add(s.cfg.Overlap)):
		state = ServingState{Current: state.Next, Previous: state.Current.Certificate}
		return s.write(ctx, state, version, next)
	case next == nil && !now.Before(current.Leaf.NotAfter.Add(-s.cfg.Validity/3)):
		issued, err := s.issue()
		if err != nil {
			return false, err
		}
		state = ServingState{Current: state.Current, Next: pairOf(issued)}
		return s.write(ctx, state, version, current)
	}
	return false, nil
}

// write writes state, read at version, and serves served once it is written.
func (s *Serving) write(ctx context.Context, state ServingState, version string, served *tls.Certificate) (bool, error) {
	if err := s.cfg.Store.Write(ctx, state, version); err != nil {
		return false, err
	}
	s.served.Store(served)
	return true, nil
}

func (s *Serving) issue() (*tls.Certificate, error) {
	return certificate.Issue(servingName, s.cfg.DNSNames, s.cfg.Now(), s.cfg.Validity)
}

// bundleOf is the previous certificate, then the current's and the successor's, as a client trusts
// them: the bundle is the same before a successor is served as after, and changes only when one is made.
func bundleOf(previous []byte, current, next *tls.Certificate) []byte {
	bundle := bytes.Clone(previous)
	if next == nil {
		return append(bundle, certificate.Bundle(current)...)
	}
	return append(bundle, certificate.Bundle(current, next)...)
}

// pairOf is issued as a Pair, its certificate encoded as certificate.Bundle encodes it.
func pairOf(issued *tls.Certificate) Pair {
	der, err := x509.MarshalPKCS8PrivateKey(issued.PrivateKey)
	if err != nil {
		// Issue makes a P-256 key, which PKCS #8 always encodes.
		panic(fmt.Sprintf("encode the serving key: %v", err))
	}
	return Pair{
		Certificate: certificate.Bundle(issued),
		Key:         pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
	}
}

// parsePair loads p, answering nil where it holds no certificate.
func parsePair(p Pair) (*tls.Certificate, error) {
	if len(p.Certificate) == 0 {
		return nil, nil
	}
	pair, err := tls.X509KeyPair(p.Certificate, p.Key)
	if err != nil {
		return nil, fmt.Errorf("load the serving pair: %w", err)
	}
	return &pair, nil
}

// sleepFor waits d, or until ctx ends.
func sleepFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
