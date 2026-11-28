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
	"sync"
	"time"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

const (
	// defaultServingValidity is how long a serving certificate is valid. A successor is made once two
	// thirds of it have passed.
	defaultServingValidity = 90 * 24 * time.Hour
	// defaultServingOverlap is how long a root is published before the gateway serves it, and how long
	// a retired root stays published after the gateway stops serving it: interface 7's TrustOverlap,
	// the hour a place answers a new root beside the old (TRUST-1), and ten minutes more. Those minutes
	// cover the connector's read of the published roots, a replica's next pass, and the skew between
	// the clock of the replica that published and that of the replica that serves.
	defaultServingOverlap = access.TrustOverlap + 10*time.Minute
	// defaultServingEvery is how often each replica reads the shared state again.
	defaultServingEvery = time.Minute
	// passTimeout bounds one pass, so a call stuck on a half-open connection stops no replica's
	// rotation for good.
	passTimeout = 30 * time.Second
	// maxServingPasses bounds the passes made at once, each after a write that changed the state.
	maxServingPasses = 4
	// servingName is the serving certificate's common name.
	servingName = "garam-model-gateway"
	// pemCertificate is a PEM certificate block's type.
	pemCertificate = "CERTIFICATE"
)

// ErrServingChanged is a write refused because another replica wrote after this one read: of the
// serving state, or of a later generation of the published roots.
var ErrServingChanged = errors.New("another replica wrote the serving state after this one read it")

// Pair is a certificate and its key, each PEM. A Pair of no certificate is none.
type Pair struct {
	Certificate []byte
	Key         []byte
}

// ServingState is the serving certificate every replica serves, shared so that each is trusted by the
// same roots.
type ServingState struct {
	// Current is the pair served now, none while no pair may be served.
	Current Pair
	// Next is the pair that will be served once it has been published for the overlap, and
	// NextPublished when it was first published, zero until it is.
	Next          Pair
	NextPublished time.Time
	// Previous is the certificate served before Current, PEM, published until PreviousUntil so that a
	// replica that has not read the state since is still trusted. A zero PreviousUntil holds it until
	// Next is served.
	Previous      []byte
	PreviousUntil time.Time
	// Generation counts the writes of the state, so a bundle of an earlier one is never published over
	// a later one's.
	Generation int64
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
	// Read answers the bundle published, PEM, and the generation of the state it was made from, zero
	// where none is.
	Read(ctx context.Context) ([]byte, int64, error)
	// Publish replaces the published bundle with bundle, of generation, or answers ErrServingChanged
	// where the store holds a later generation's.
	Publish(ctx context.Context, bundle []byte, generation int64) error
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
	// Timeout bounds one pass, 30 seconds by default.
	Timeout time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Serving is the gateway's serving certificate: one pair every replica serves, made by the first that
// finds none, and replaced by a successor that is published, beside it, for the overlap before any
// replica serves it. A retired root stays published for the overlap, and no longer. Its key is held
// in the store, read by the gateway alone.
type Serving struct {
	cfg ServingConfig

	mu     sync.Mutex
	served *tls.Certificate
	// pendingUntil is when a successor may be served, while the state holds no pair that may be:
	// until then the gateway answers no call (Pending).
	pendingUntil time.Time
	pending      bool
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
	if cfg.Timeout <= 0 {
		cfg.Timeout = passTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Serving{cfg: cfg}, nil
}

// GetCertificate is tls.Config's GetCertificate: the pair the shared state last held as current, or,
// while it holds none that may be served, the one this replica served before.
func (s *Serving) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.served == nil {
		return nil, errors.New("no serving certificate is loaded")
	}
	return s.served, nil
}

// Pending answers whether the shared state holds no pair that may be served, and how long until its
// successor may be. While it does, the gateway answers every call 503 with Retry-After.
func (s *Serving) Pending() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pending {
		return 0, false
	}
	return max(s.pendingUntil.Sub(s.cfg.Now()), time.Second), true
}

// Load reads the shared state until it has been read once, making the first pair where there is none,
// and answers ctx's error where it ends first.
func (s *Serving) Load(ctx context.Context) error {
	wait := time.Second
	for {
		err := s.Update(ctx)
		if err == nil {
			return nil
		}
		s.cfg.Log.Warn("the serving certificate's state is not read yet; reading it again", "error", err, "wait", wait)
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
// writes nothing, at most maxServingPasses, each bounded by Timeout. Run calls it every Every.
func (s *Serving) Update(ctx context.Context) error {
	var err error
	for range maxServingPasses {
		var wrote bool
		wrote, err = s.bounded(ctx)
		if !wrote && !errors.Is(err, ErrServingChanged) {
			return err
		}
	}
	return err
}

func (s *Serving) bounded(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	return s.pass(ctx)
}

// pass reads the shared state and the published roots, publishes the roots the state's certificates
// are, and takes the step the state is due. It answers whether it wrote.
//   - A pair the published roots do not hold, where roots are published, is no pair a client trusts:
//     it is published as the successor and served only once published for the overlap. So is the pair
//     made where none is held, as a lost or emptied Secret leaves it. Only where nothing is published,
//     as at the first start, is a new pair served at once, since it replaces no root.
//   - A successor is made once two thirds of the current's validity have passed, its publish is
//     recorded, and it is served once published for the overlap.
//   - A retired root leaves the published roots once the overlap after it was retired has passed.
func (s *Serving) pass(ctx context.Context) (bool, error) {
	state, version, err := s.cfg.Store.Read(ctx)
	if err != nil {
		return false, err
	}
	published, generation, err := s.cfg.Trust.Read(ctx)
	if err != nil {
		return false, err
	}
	switch {
	case generation <= state.Generation:
	case len(state.Current.Certificate) == 0 && len(state.Next.Certificate) == 0:
		// A Secret lost or emptied starts its generations again; it takes up the published one's.
		state.Generation = generation
	default:
		// The roots were published from a state later than the one read.
		return false, ErrServingChanged
	}
	now := s.cfg.Now()
	read := state
	current, next := s.loaded(&state, now)
	nothingPublished := len(bytes.TrimSpace(published)) == 0
	if current != nil && !nothingPublished && !holds(published, current) {
		s.cfg.Log.Error("the serving pair the shared state holds was never published; it is published, and served " +
			"once published for the overlap")
		if next == nil {
			state.Next, state.NextPublished, next = state.Current, time.Time{}, current
		}
		state.Current, current = Pair{}, nil
	}
	if current == nil && next == nil {
		issued, err := s.issue()
		if err != nil {
			return false, err
		}
		if nothingPublished {
			state.Current, current = pairOf(issued), issued
		} else {
			s.cfg.Log.Error("the shared state holds no serving pair; a new one is published, and served once " +
				"published for the overlap")
			state.Next, state.NextPublished, next = pairOf(issued), time.Time{}, issued
		}
	}
	if current == nil && len(state.Previous) == 0 {
		// The pair this replica serves while none may be is kept published, so a call reaching it is
		// answered 503 rather than refused at the handshake, until the successor is served.
		if served := s.servedLeaf(now); served != nil && !holds(certificate.Bundle(next), served) {
			state.Previous, state.PreviousUntil = certificate.Bundle(served), time.Time{}
		}
	}
	if !sameState(state, read) {
		return s.write(ctx, state, version, now)
	}
	s.serve(state, now)
	if err := s.cfg.Trust.Publish(ctx, bundleOf(state.Previous, current, next), state.Generation); err != nil {
		return false, fmt.Errorf("publish the serving certificates: %w", err)
	}
	switch {
	case next != nil && state.NextPublished.IsZero():
		state.NextPublished = now
	case next != nil && !now.Before(state.NextPublished.Add(s.cfg.Overlap)):
		if current != nil {
			state.Previous = certificate.Bundle(current)
		}
		state.Current, state.Next, state.NextPublished = state.Next, Pair{}, time.Time{}
		state.PreviousUntil = now.Add(s.cfg.Overlap)
	case next == nil && !now.Before(current.Leaf.NotAfter.Add(-s.cfg.Validity/3)):
		issued, err := s.issue()
		if err != nil {
			return false, err
		}
		state.Next = pairOf(issued)
	default:
		return false, nil
	}
	return s.write(ctx, state, version, now)
}

// loaded parses state's pairs and its previous certificate, dropping from state what no longer may be
// published: a pair that does not load, a current pair that has expired, a previous certificate past
// its time or that is no certificate.
func (s *Serving) loaded(state *ServingState, now time.Time) (current, next *tls.Certificate) {
	current, err := parsePair(state.Current)
	if err != nil {
		s.cfg.Log.Error("the serving pair does not load; it is replaced", "error", err)
	}
	if current != nil && !now.Before(current.Leaf.NotAfter) {
		s.cfg.Log.Warn("the serving pair has expired; it is replaced", "notAfter", current.Leaf.NotAfter)
		current = nil
	}
	if current == nil {
		state.Current = Pair{}
	}
	next, err = parsePair(state.Next)
	if err != nil {
		s.cfg.Log.Warn("the successor serving pair does not load; it is made again", "error", err)
	}
	if next == nil {
		state.Next, state.NextPublished = Pair{}, time.Time{}
	}
	previous, err := certificatesOf(state.Previous)
	if err != nil {
		s.cfg.Log.Warn("the previous serving certificate does not load; it is no longer published", "error", err)
	}
	switch {
	case !state.PreviousUntil.IsZero() && !now.Before(state.PreviousUntil):
		previous = nil
	case state.PreviousUntil.IsZero() && next == nil:
		// A previous certificate held until a successor is served, where there is none.
		previous = nil
	}
	if previous == nil {
		state.Previous, state.PreviousUntil = nil, time.Time{}
	} else {
		state.Previous = previous
	}
	return current, next
}

// write writes state, read at version, as the next generation, and serves what it holds once it is
// written.
func (s *Serving) write(ctx context.Context, state ServingState, version string, now time.Time) (bool, error) {
	state.Generation++
	if err := s.cfg.Store.Write(ctx, state, version); err != nil {
		return false, err
	}
	s.serve(state, now)
	return true, nil
}

// serve serves state's current pair, or, where it holds none, marks the gateway pending until its
// successor may be served and keeps serving what it served before.
func (s *Serving) serve(state ServingState, now time.Time) {
	current, _ := parsePair(state.Current)
	s.mu.Lock()
	defer s.mu.Unlock()
	if current != nil {
		s.served, s.pending = current, false
		return
	}
	s.pending = true
	s.pendingUntil = now.Add(s.cfg.Overlap)
	if !state.NextPublished.IsZero() {
		s.pendingUntil = state.NextPublished.Add(s.cfg.Overlap)
	}
}

// servedLeaf is the pair this replica serves, where it is still valid at now.
func (s *Serving) servedLeaf(now time.Time) *tls.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.served == nil || !now.Before(s.served.Leaf.NotAfter) {
		return nil
	}
	return s.served
}

// sameState answers whether a and b hold the same state.
func sameState(a, b ServingState) bool {
	return bytes.Equal(a.Current.Certificate, b.Current.Certificate) && bytes.Equal(a.Current.Key, b.Current.Key) &&
		bytes.Equal(a.Next.Certificate, b.Next.Certificate) && bytes.Equal(a.Next.Key, b.Next.Key) &&
		a.NextPublished.Equal(b.NextPublished) && bytes.Equal(a.Previous, b.Previous) &&
		a.PreviousUntil.Equal(b.PreviousUntil) && a.Generation == b.Generation
}

func (s *Serving) issue() (*tls.Certificate, error) {
	return certificate.Issue(servingName, s.cfg.DNSNames, s.cfg.Now(), s.cfg.Validity)
}

// bundleOf is the previous certificates, then the current's and the successor's, as a client trusts
// them: the bundle is the same before a successor is served as after, and changes when one is made or
// a retired root leaves it.
func bundleOf(previous []byte, current, next *tls.Certificate) []byte {
	bundle := bytes.Clone(previous)
	for _, held := range []*tls.Certificate{current, next} {
		if held != nil {
			bundle = append(bundle, certificate.Bundle(held)...)
		}
	}
	return bundle
}

// holds answers whether the PEM bundle holds held's certificate.
func holds(bundle []byte, held *tls.Certificate) bool {
	for rest := bundle; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return false
		}
		if block.Type == pemCertificate && bytes.Equal(block.Bytes, held.Leaf.Raw) {
			return true
		}
	}
}

// certificatesOf is the PEM of previous's certificates, each parsed, and nil where it holds none. A
// block that is no certificate, or one that does not parse, refuses the whole of it, so nothing but
// certificates is ever published.
func certificatesOf(previous []byte) ([]byte, error) {
	var out bytes.Buffer
	for rest := previous; len(bytes.TrimSpace(rest)) > 0; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil || block.Type != pemCertificate {
			return nil, errors.New("it holds what is no PEM certificate")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, fmt.Errorf("a certificate does not parse: %w", err)
		}
		_ = pem.Encode(&out, &pem.Block{Type: pemCertificate, Bytes: block.Bytes})
	}
	if out.Len() == 0 {
		return nil, nil
	}
	return out.Bytes(), nil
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
