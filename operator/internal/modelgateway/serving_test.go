package modelgateway_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/modelgateway"
)

const servingDNSName = "garam-model-gateway.garam-system.svc"

// memoryStore stands in for the serving Secret every replica shares. beforeWrite, where set, runs once
// before the next write, as another replica's write between this one's read and write does, and
// refuse refuses every write while it is set.
type memoryStore struct {
	mu          sync.Mutex
	state       modelgateway.ServingState
	version     int
	beforeWrite func()
	refuse      bool
}

func (m *memoryStore) Read(context.Context) (modelgateway.ServingState, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, strconv.Itoa(m.version), nil
}

func (m *memoryStore) Write(_ context.Context, state modelgateway.ServingState, version string) error {
	m.mu.Lock()
	before := m.beforeWrite
	m.beforeWrite = nil
	m.mu.Unlock()
	if before != nil {
		before()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse {
		return errors.New("the API server is unreachable")
	}
	if version != strconv.Itoa(m.version) {
		return modelgateway.ErrServingChanged
	}
	m.state = state
	m.version++
	return nil
}

func (m *memoryStore) refusing(refuse bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refuse = refuse
}

func (m *memoryStore) held() modelgateway.ServingState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// trustBundles stands in for the trust ConfigMap: it holds the bundle last published, and refuses the
// next fail publishes that would change it.
type trustBundles struct {
	mu     sync.Mutex
	bundle []byte
	fail   int
}

func (b *trustBundles) Publish(_ context.Context, bundle []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail > 0 && !bytes.Equal(bundle, b.bundle) {
		b.fail--
		return errors.New("the API server is unreachable")
	}
	b.bundle = bytes.Clone(bundle)
	return nil
}

func (b *trustBundles) published() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bundle
}

func (b *trustBundles) failing(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = n
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// replica is one gateway replica's serving certificate over store and trust, loaded.
func replica(t *testing.T, store modelgateway.ServingStore, trust modelgateway.TrustStore, c *clock) *modelgateway.Serving {
	t.Helper()
	s, err := modelgateway.NewServing(modelgateway.ServingConfig{
		Store: store, Trust: trust, DNSNames: []string{servingDNSName}, Now: c.Now,
	})
	require.NoError(t, err)
	require.NoError(t, s.Load(context.Background()))
	return s
}

// served is the certificate s answers a handshake with.
func served(t *testing.T, s *modelgateway.Serving) []byte {
	t.Helper()
	certificate, err := s.GetCertificate(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	return certificate.Leaf.Raw
}

// verifies answers whether the certificate der is verified for servingDNSName at now by bundle's roots
// alone.
func verifies(t *testing.T, bundle, der []byte, now time.Time) bool {
	t.Helper()
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(bundle), "the bundle holds certificates")
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: servingDNSName, CurrentTime: now})
	return err == nil
}

// update is one replica's pass over the shared state, as Run makes it every minute.
func update(t *testing.T, s *modelgateway.Serving) {
	t.Helper()
	require.NoError(t, s.Update(context.Background()))
}

func TestServing_EveryReplicaServesOnePairThePublishedBundleAloneVerifies(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)

	assert.Equal(t, served(t, first), served(t, second), "the second replica serves the pair the first made")
	require.NoError(t, access.CheckTrust(string(trust.published())), "the bundle is a model's trust TRUST-1 takes")
	assert.True(t, verifies(t, trust.published(), served(t, first), c.Now()))

	other := replica(t, &memoryStore{}, &trustBundles{}, c)
	assert.False(t, verifies(t, trust.published(), served(t, other), c.Now()),
		"control: the pair of a gateway of another store is not verified by the bundle")
}

func TestServing_PublishesTheSuccessorForTheOverlapBeforeAnyReplicaServesIt(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)
	current := served(t, first)
	alone := trust.published()

	c.advance(60*24*time.Hour - time.Minute)
	update(t, first)
	assert.Empty(t, store.held().Next.Certificate, "no successor before two thirds of the validity")
	c.advance(time.Minute)
	update(t, first)
	require.NotEmpty(t, store.held().Next.Certificate, "a successor once two thirds of the validity passed")
	beside := trust.published()
	assert.NotEqual(t, alone, beside, "the successor is published")
	assert.Equal(t, current, served(t, first), "the successor is not served once published")
	update(t, second)
	assert.Equal(t, current, served(t, second))

	overlap := access.TrustOverlap + 10*time.Minute
	c.advance(overlap - time.Second)
	update(t, first)
	update(t, second)
	assert.Equal(t, current, served(t, first), "the successor is not served within the overlap")

	c.advance(time.Second)
	store.refusing(true)
	assert.Error(t, first.Update(context.Background()))
	assert.Equal(t, current, served(t, first), "a successor whose serving was not written is not served")
	store.refusing(false)
	update(t, first)
	next := served(t, first)
	assert.NotEqual(t, current, next, "the successor is served once published for the overlap")
	assert.True(t, verifies(t, beside, next, c.Now()), "the bundle published for the overlap verifies it")
	assert.Equal(t, beside, trust.published(), "serving the successor changes no published root")
	assert.Equal(t, current, served(t, second), "a replica that has not read the state since serves the last pair")
	assert.True(t, verifies(t, trust.published(), served(t, second), c.Now()),
		"which the published bundle still verifies")
	update(t, second)
	assert.Equal(t, next, served(t, second))
}

func TestServing_ServesNoSuccessorUntilItHasBeenPublishedForTheOverlap(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	current := served(t, s)

	c.advance(60 * 24 * time.Hour)
	trust.failing(1000)
	assert.Error(t, s.Update(context.Background()), "a publish that fails is reported")
	require.NotEmpty(t, store.held().Next.Certificate, "the successor is made before it is published")
	assert.True(t, store.held().NextPublished.IsZero(), "a successor no publish carried has not been published")

	c.advance(2 * time.Hour)
	assert.Error(t, s.Update(context.Background()))
	assert.Equal(t, current, served(t, s), "a successor never published is not served past the overlap")

	trust.failing(0)
	update(t, s)
	assert.Equal(t, current, served(t, s), "the overlap runs from the successor's publish")
	c.advance(access.TrustOverlap + 10*time.Minute)
	update(t, s)
	assert.NotEqual(t, current, served(t, s), "control: the successor is served once published for the overlap")
}

func TestServing_MakesOneSuccessorOfTwoReplicasWritingAtOnce(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)

	c.advance(60 * 24 * time.Hour)
	// The first replica writes its successor between the second's read and its write.
	store.mu.Lock()
	store.beforeWrite = func() { update(t, first) }
	store.mu.Unlock()
	update(t, second)
	successor := store.held().Next.Certificate
	require.NotEmpty(t, successor)
	update(t, first)
	assert.Equal(t, successor, store.held().Next.Certificate, "the second replica's write did not replace the first's")

	c.advance(access.TrustOverlap + 10*time.Minute)
	update(t, first)
	update(t, second)
	assert.Equal(t, served(t, first), served(t, second), "both replicas serve the one successor")
}

func TestServing_ReplacesAnExpiredPairAtOnce(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	expired := served(t, s)

	c.advance(90*24*time.Hour + time.Minute)
	update(t, s)
	assert.NotEqual(t, expired, served(t, s), "a pair past its validity is replaced")
	assert.True(t, verifies(t, trust.published(), served(t, s), c.Now()), "and its successor is published")
}

func TestServing_AnswersNoHandshakeBeforeItIsLoaded(t *testing.T) {
	s, err := modelgateway.NewServing(modelgateway.ServingConfig{
		Store: &memoryStore{}, Trust: &trustBundles{}, DNSNames: []string{servingDNSName},
	})
	require.NoError(t, err)
	_, err = s.GetCertificate(&tls.ClientHelloInfo{})
	assert.Error(t, err)
}
