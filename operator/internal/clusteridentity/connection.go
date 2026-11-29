package clusteridentity

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/garamsh/garam-bot/operator/internal/machinetoken"
)

// connection is an established identity. The key lives here and in the KeyStore, and nowhere else.
type connection struct {
	s *service

	// rotating is held for the whole of a rotation, so two never run at once.
	rotating sync.Mutex
	// registering is held for the whole of a registration after a refusal, so two never run at once.
	registering sync.Mutex
	// registerAfter is when a token garam throttled may be presented again.
	registerAfter time.Time

	mu    sync.Mutex
	state State
	// source exchanges under state.Key. A promotion replaces it, so no token of the predecessor is held on.
	source *machinetoken.Source
}

func newConnection(s *service, state State) *connection {
	c := &connection{s: s, state: state}
	c.source = s.newSource(c, state.Record.TokenURL)
	return c
}

func (c *connection) Cluster() GRN {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Record.Cluster
}

// Signer is the machinetoken.Identity every exchange of this connection signs as: the current key.
func (c *connection) Signer() (machinetoken.Signer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return signerOf(c.state.Key, *c.state.Record), nil
}

// Client follows redirects as the configured client does: the token is carried on every hop, so the
// connector's client follows none.
func (c *connection) Client() *http.Client {
	return &http.Client{Transport: bearer{c: c, base: c.s.transport()}, CheckRedirect: c.s.cfg.HTTP.CheckRedirect}
}

func (c *connection) Token(ctx context.Context) (string, error) {
	state, source := c.current()
	token, err := source.Token(ctx)
	if invalidClient(err) && c.reregister(ctx, state.Key) {
		_, source = c.current()
		return source.Token(ctx)
	}
	return token, err
}

// invalidClient is an exchange garam refused because the key authenticates no record.
func invalidClient(err error) bool {
	var failed *machinetoken.Error
	return errors.As(err, &failed) && failed.Reason == machinetoken.ReasonInvalidClient
}

// reregister registers under a new key, with a token the file holds that is neither the one presented
// last nor the one that registered the record, where stale, the key an exchange was refused under, is
// still the record's key (ADR 0088 decision 7). It answers whether the record's key is no longer stale.
// The old key authenticates nothing, so the new one replaces it as soon as it is stored: a registration
// whose answer is lost leaves the record unbound until a new token is given.
func (c *connection) reregister(ctx context.Context, stale *rsa.PrivateKey) bool {
	c.registering.Lock()
	defer c.registering.Unlock()
	state, _ := c.current()
	if state.Key != stale {
		return true
	}
	if c.s.cfg.Now().Before(c.registerAfter) {
		return false
	}
	token, ok := c.s.newToken(state)
	if !ok {
		return false
	}
	key, err := c.s.cfg.GenerateKey()
	if err != nil {
		c.s.cfg.Log.Error("generate a key to register again", "error", err)
		return false
	}
	state.Key, state.Successor = key, nil
	c.s.cfg.Log.Warn("garam refused the cluster's key; registering again with the new registration token",
		"cluster", state.Record.Cluster)
	state, wait, err := c.s.present(ctx, state, token)
	if err != nil {
		c.s.cfg.Log.Error("register again", "error", err)
		return false
	}
	if wait > 0 {
		c.registerAfter = c.s.cfg.Now().Add(wait)
	}
	c.set(state)
	return state.Registered == tokenDigest(token)
}

func (c *connection) Invalidate(token string) {
	_, source := c.current()
	source.Invalidate(token)
}

func (c *connection) TokenURL() string {
	state, _ := c.current()
	return state.Record.TokenURL
}

// set replaces the state held, and the source with it where the key changed.
func (c *connection) set(state State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state.Key != c.state.Key {
		c.source = c.s.newSource(c, state.Record.TokenURL)
	}
	c.state = state
}

// save stores state. Where another process wrote the store since, nothing is written over it: the
// connection takes up what is stored, and the error is ErrAnotherWriter, on which Run stops.
func (c *connection) save(ctx context.Context, state State) error {
	err := c.s.cfg.Store.Save(ctx, state)
	if errors.Is(err, ErrAnotherWriter) {
		if stored, loadErr := c.s.cfg.Store.Load(ctx); loadErr == nil && stored.Record != nil {
			c.set(stored)
		}
	}
	return err
}

func (c *connection) current() (State, *machinetoken.Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state, c.source
}

// bearer carries the connection's token, through the source held when each request is sent.
type bearer struct {
	c    *connection
	base http.RoundTripper
}

func (b bearer) RoundTrip(request *http.Request) (*http.Response, error) {
	state, source := b.c.current()
	response, err := (&machinetoken.Transport{Source: source, Base: b.base}).RoundTrip(request)
	if !invalidClient(err) {
		return response, err
	}
	again, ok := sendAgain(request)
	if !ok || !b.c.reregister(request.Context(), state.Key) {
		return response, err
	}
	_, source = b.c.current()
	return (&machinetoken.Transport{Source: source, Base: b.base}).RoundTrip(again)
}

// sendAgain is request with a body to send once more, where it has one.
func sendAgain(request *http.Request) (*http.Request, bool) {
	again := request.Clone(request.Context())
	if request.Body == nil || request.Body == http.NoBody {
		return again, true
	}
	if request.GetBody == nil {
		return nil, false
	}
	body, err := request.GetBody()
	again.Body = body
	return again, err == nil
}

// staticIdentity is an Identity of one key, for the exchange ROT-5 tries with a successor.
type staticIdentity machinetoken.Signer

func (s staticIdentity) Signer() (machinetoken.Signer, error) { return machinetoken.Signer(s), nil }

// signerOf is key signing as record's client.
func signerOf(key *rsa.PrivateKey, record Record) machinetoken.Signer {
	return machinetoken.Signer{Key: key, ClientID: record.ClientID, TokenURL: record.TokenURL}
}

func (s *service) newSource(identity machinetoken.Identity, tokenURL string) *machinetoken.Source {
	return machinetoken.NewSource(machinetoken.Config{
		Endpoint: tokenURL,
		Identity: identity,
		HTTP:     s.cfg.HTTP,
		Now:      s.cfg.Now,
		Random:   s.cfg.Random,
	})
}

// transport is the base every request is sent over: the configured client's, verifying the root.
func (s *service) transport() http.RoundTripper {
	if s.cfg.HTTP.Transport != nil {
		return s.cfg.HTTP.Transport
	}
	return http.DefaultTransport
}
