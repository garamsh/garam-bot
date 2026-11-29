package replicaserving_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/replicaserving"
)

// servingName is the name the serving certificates are issued under.
const (
	servingName = "garam-model-gateway"
)

const (
	servingDNSName = "garam-model-gateway.garam-system.svc"
	// overlap is the default overlap: TrustOverlap and ten minutes.
	overlap = access.TrustOverlap + 10*time.Minute
	// rotationDue is when a successor is due after its pair is made: two thirds of 90 days.
	rotationDue = 60 * 24 * time.Hour
)

// memoryStore stands in for the serving Secret every replica shares. beforeWrite, where set, runs once
// before the next write, as another replica's write between this one's read and write does; refuse
// refuses every write while it is set; stale, where set, is answered once in place of the state; and
// block holds every read until its context ends.
type memoryStore struct {
	mu          sync.Mutex
	state       replicaserving.ServingState
	version     int
	beforeWrite func()
	refuse      bool
	stale       *replicaserving.ServingState
	block       bool
}

func (m *memoryStore) Read(ctx context.Context) (replicaserving.ServingState, string, error) {
	m.mu.Lock()
	block := m.block
	m.mu.Unlock()
	if block {
		<-ctx.Done()
		return replicaserving.ServingState{}, "", ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stale != nil {
		stale := *m.stale
		m.stale = nil
		return stale, strconv.Itoa(m.version - 1), nil
	}
	return m.state, strconv.Itoa(m.version), nil
}

func (m *memoryStore) Write(_ context.Context, state replicaserving.ServingState, version string) error {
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
		return replicaserving.ErrServingChanged
	}
	m.state = state
	m.version++
	return nil
}

func (m *memoryStore) set(change func(m *memoryStore)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(m)
}

func (m *memoryStore) held() replicaserving.ServingState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// trustBundles stands in for the trust ConfigMap: it holds the bundle last published and its
// generation, refuses a bundle of an earlier generation and counts it, refuses the next fail
// publishes that would change the bundle, and counts the publishes it took and those that changed it.
type trustBundles struct {
	mu         sync.Mutex
	bundle     []byte
	generation int64
	fail       int
	published  int
	changes    int
	stale      int
}

func (b *trustBundles) Read(context.Context) ([]byte, int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.bundle), b.generation, nil
}

func (b *trustBundles) Publish(_ context.Context, bundle []byte, generation int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if generation < b.generation {
		b.stale++
		return replicaserving.ErrServingChanged
	}
	if b.fail > 0 && !bytes.Equal(bundle, b.bundle) {
		b.fail--
		return errors.New("the API server is unreachable")
	}
	if !bytes.Equal(bundle, b.bundle) {
		b.changes++
	}
	b.bundle, b.generation = bytes.Clone(bundle), generation
	b.published++
	return nil
}

func (b *trustBundles) roots() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	var held [][]byte
	for rest := b.bundle; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return held
		}
		held = append(held, block.Bytes)
	}
}

func (b *trustBundles) raw() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.bundle)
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
func replica(t *testing.T, store replicaserving.ServingStore, trust replicaserving.TrustStore, c *clock) *replicaserving.Serving {
	t.Helper()
	s, err := replicaserving.NewServing(replicaserving.ServingConfig{
		Store: store, Trust: trust, Name: servingName, DNSNames: []string{servingDNSName}, Now: c.Now,
	})
	require.NoError(t, err)
	require.NoError(t, s.Load(context.Background()))
	return s
}

// served is the certificate s answers a handshake with.
func served(t *testing.T, s *replicaserving.Serving) []byte {
	t.Helper()
	held, err := s.GetCertificate(&tls.ClientHelloInfo{})
	require.NoError(t, err)
	return held.Leaf.Raw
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
func update(t *testing.T, s *replicaserving.Serving) {
	t.Helper()
	require.NoError(t, s.Update(context.Background()))
}

func pending(s *replicaserving.Serving) bool {
	_, held := s.Pending()
	return held
}

func TestServing_EveryReplicaServesOnePairThePublishedBundleAloneVerifies(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)

	assert.False(t, pending(first), "the first pair, which replaces no root, is served at once")
	assert.Equal(t, served(t, first), served(t, second), "the second replica serves the pair the first made")
	require.NoError(t, access.CheckTrust(string(trust.raw())), "the bundle is a model's trust TRUST-1 takes")
	assert.Equal(t, [][]byte{served(t, first)}, trust.roots(), "the bundle holds the pair served alone")
	assert.True(t, verifies(t, trust.raw(), served(t, first), c.Now()))

	other := replica(t, &memoryStore{}, &trustBundles{}, c)
	assert.False(t, verifies(t, trust.raw(), served(t, other), c.Now()),
		"control: the pair of a gateway of another store is not verified by the bundle")
}

func TestServing_PublishesTheSuccessorForTheOverlapBeforeAnyReplicaServesIt(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)
	current := served(t, first)

	c.advance(rotationDue - time.Minute)
	update(t, first)
	assert.Empty(t, store.held().Next.Certificate, "no successor before two thirds of the validity")
	c.advance(time.Minute)
	update(t, first)
	require.NotEmpty(t, store.held().Next.Certificate, "a successor once two thirds of the validity passed")
	beside := trust.raw()
	assert.Len(t, trust.roots(), 2, "the successor is published beside the pair served")
	assert.Equal(t, current, served(t, first), "the successor is not served once published")
	update(t, second)
	assert.Equal(t, current, served(t, second))

	c.advance(overlap - time.Second)
	update(t, first)
	update(t, second)
	assert.Equal(t, current, served(t, first), "the successor is not served within the overlap")

	c.advance(time.Second)
	store.set(func(m *memoryStore) { m.refuse = true })
	assert.Error(t, first.Update(context.Background()))
	assert.Equal(t, current, served(t, first), "a successor whose serving was not written is not served")
	store.set(func(m *memoryStore) { m.refuse = false })
	update(t, first)
	next := served(t, first)
	assert.NotEqual(t, current, next, "the successor is served once published for the overlap")
	assert.True(t, verifies(t, beside, next, c.Now()), "the bundle published for the overlap verifies it")
	assert.Equal(t, beside, trust.raw(), "serving the successor changes no published root")
	assert.Equal(t, current, served(t, second), "a replica that has not read the state since serves the last pair")
	assert.True(t, verifies(t, trust.raw(), served(t, second), c.Now()), "which the published bundle still verifies")
	update(t, second)
	assert.Equal(t, next, served(t, second))
}

func TestServing_PublishesARetiredRootForTheOverlapAfterItsSuccessorIsServedAndNoLonger(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	first := served(t, s)

	// rotate makes a successor, publishes it for the overlap and serves it, and answers it.
	rotate := func() []byte {
		t.Helper()
		before := served(t, s)
		c.advance(rotationDue)
		update(t, s)
		require.Len(t, trust.roots(), 2, "the successor beside the pair served")
		c.advance(overlap)
		update(t, s)
		after := served(t, s)
		require.NotEqual(t, before, after)
		return after
	}

	second := rotate()
	assert.Equal(t, [][]byte{first, second}, trust.roots(), "the retired root is published within the overlap")
	c.advance(overlap - time.Second)
	update(t, s)
	assert.Equal(t, [][]byte{first, second}, trust.roots(), "a second before the overlap has passed")
	c.advance(time.Second)
	update(t, s)
	assert.Equal(t, [][]byte{second}, trust.roots(), "the retired root leaves the bundle once the overlap passed")

	third := rotate()
	assert.Equal(t, [][]byte{second, third}, trust.roots(), "the second rotation's retired root, within its overlap")
	c.advance(overlap)
	update(t, s)
	assert.Equal(t, [][]byte{third}, trust.roots(), "the second rotation's retired root leaves the bundle too")
	require.NoError(t, access.CheckTrust(string(trust.raw())))
}

func TestServing_ServesNoSuccessorUntilItHasBeenPublishedForTheOverlap(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	current := served(t, s)

	c.advance(rotationDue)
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
	c.advance(overlap)
	update(t, s)
	assert.NotEqual(t, current, served(t, s), "control: the successor is served once published for the overlap")
}

func TestServing_MakesOneSuccessorOfTwoReplicasWritingAtOnce(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)

	c.advance(rotationDue)
	// The first replica writes its successor between the second's read and its write.
	store.set(func(m *memoryStore) { m.beforeWrite = func() { update(t, first) } })
	update(t, second)
	successor := store.held().Next.Certificate
	require.NotEmpty(t, successor)
	update(t, first)
	assert.Equal(t, successor, store.held().Next.Certificate, "the second replica's write did not replace the first's")

	c.advance(overlap)
	update(t, first)
	update(t, second)
	assert.Equal(t, served(t, first), served(t, second), "both replicas serve the one successor")
}

func TestServing_PublishesNoBundleOfAStateOlderThanThePublishedOne(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)
	old := store.held()

	c.advance(rotationDue)
	update(t, first)
	withSuccessor := trust.raw()
	require.Len(t, trust.roots(), 2)

	// The second replica's read is of the state before the successor was made, as a read that lost the
	// race to the first's write is.
	trust.mu.Lock()
	changes := trust.changes
	trust.mu.Unlock()
	store.set(func(m *memoryStore) { m.stale = &old })
	update(t, second)
	assert.Equal(t, withSuccessor, trust.raw(), "a bundle of an earlier state was published over a later one's")
	trust.mu.Lock()
	defer trust.mu.Unlock()
	assert.Zero(t, trust.stale, "a replica that read an earlier state than the published one publishes nothing of it")
	assert.Equal(t, changes, trust.changes, "a bundle of an earlier state was published, if only for a pass")
}

func TestServing_ServesNoNewRootOfALostSecretUntilItHasBeenPublishedForTheOverlap(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	first := replica(t, store, trust, c)
	second := replica(t, store, trust, c)
	old := served(t, first)

	// The Secret is emptied while the replicas run, as an apply that writes its data does.
	store.set(func(m *memoryStore) { m.state = replicaserving.ServingState{} })
	update(t, first)
	update(t, second)
	for _, s := range []*replicaserving.Serving{first, second} {
		assert.Equal(t, old, served(t, s), "no replica serves a root no client was answered")
		wait, held := s.Pending()
		assert.True(t, held, "the gateway answers no call while it may serve no pair")
		assert.Greater(t, wait, overlap-time.Minute, "and says to come back once the new root has been published")
	}
	roots := trust.roots()
	require.Len(t, roots, 2, "the new root is published beside the one served")
	assert.Equal(t, old, roots[0])
	fresh := roots[1]

	c.advance(overlap / 2)
	update(t, first)
	wait, _ := first.Pending()
	assert.LessOrEqual(t, wait, overlap/2, "Retry-After counts from the new root's publish")
	c.advance(overlap/2 - time.Second)
	update(t, first)
	assert.True(t, pending(first), "the new root is not served within the overlap")
	c.advance(time.Second)
	update(t, first)
	update(t, second)
	for _, s := range []*replicaserving.Serving{first, second} {
		assert.False(t, pending(s))
		assert.Equal(t, fresh, served(t, s), "the new root is served once published for the overlap")
	}
	c.advance(overlap)
	update(t, first)
	assert.Equal(t, [][]byte{fresh}, trust.roots(), "the root the lost Secret held leaves the bundle after the overlap")
}

func TestServing_ServesNoPairEditedIntoTheSecretUntilItHasBeenPublishedForTheOverlap(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	old := served(t, s)
	edited, err := certificate.Issue("edited", []string{servingDNSName}, c.Now(), 90*24*time.Hour)
	require.NoError(t, err)
	encoded := pairPEM(t, edited)
	store.set(func(m *memoryStore) { m.state.Current = encoded })

	update(t, s)
	assert.Equal(t, old, served(t, s), "a pair no client was answered is not served")
	assert.True(t, pending(s))
	assert.Contains(t, trust.roots(), edited.Leaf.Raw, "it is published")
	c.advance(overlap)
	update(t, s)
	assert.Equal(t, edited.Leaf.Raw, served(t, s), "it is served once published for the overlap")
}

func TestServing_PromotesAPublishedSuccessorPastItsOverlapWhenTheCurrentPairExpired(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	c.advance(rotationDue)
	update(t, s)
	successor := store.held().Next.Certificate
	require.NotEmpty(t, successor)

	// The gateway is down until past the current pair's validity.
	c.advance(31 * 24 * time.Hour)
	update(t, s)
	assert.False(t, pending(s), "the published successor is served at once")
	assert.Equal(t, successor, store.held().Current.Certificate, "and no new root is made")
}

func TestServing_ServesNoPairPastItsValidity(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	expired := served(t, s)

	// The gateway is down past the pair's validity, before any successor was made.
	c.advance(91 * 24 * time.Hour)
	update(t, s)
	assert.Empty(t, store.held().Current.Certificate, "an expired pair is no current pair")
	assert.True(t, pending(s), "the gateway answers no call until a pair that may be served is")
	c.advance(overlap)
	update(t, s)
	assert.False(t, pending(s))
	assert.NotEqual(t, expired, served(t, s))
	assert.True(t, verifies(t, trust.raw(), served(t, s), c.Now()))
}

func TestServing_PublishesThePreviousRootAsACertificateAlone(t *testing.T) {
	c := &clock{now: time.Now()}
	store, trust := &memoryStore{}, &trustBundles{}
	s := replica(t, store, trust, c)
	c.advance(rotationDue)
	update(t, s)
	c.advance(overlap)
	update(t, s)
	require.Len(t, trust.roots(), 2, "the retired root is published")

	// A key appended to the retired root's PEM, as an edit of the Secret could leave it.
	store.set(func(m *memoryStore) {
		m.state.Previous = append(bytes.Clone(m.state.Previous), pairPEM(t, mustIssue(t, c)).Key...)
	})
	update(t, s)
	assert.NotContains(t, string(trust.raw()), "PRIVATE KEY", "no key is published")
	assert.NoError(t, access.CheckTrust(string(trust.raw())))
	assert.Len(t, trust.roots(), 1, "a previous root that is not certificates alone is published no more")
}

func TestServing_BoundsEachPassInTime(t *testing.T) {
	c := &clock{now: time.Now()}
	store := &memoryStore{}
	s, err := replicaserving.NewServing(replicaserving.ServingConfig{
		Store: store, Trust: &trustBundles{}, Name: servingName, DNSNames: []string{servingDNSName}, Now: c.Now, Timeout: 50 * time.Millisecond,
	})
	require.NoError(t, err)
	require.NoError(t, s.Load(context.Background()))
	store.set(func(m *memoryStore) { m.block = true })

	done := make(chan error, 1)
	go func() { done <- s.Update(context.Background()) }()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.DeadlineExceeded, "a pass stuck on a read ends at its timeout")
	case <-time.After(5 * time.Second):
		t.Fatal("a pass stuck on a read holds the replica's rotation")
	}
}

func TestServing_AnswersNoHandshakeBeforeItIsLoaded(t *testing.T) {
	s, err := replicaserving.NewServing(replicaserving.ServingConfig{
		Store: &memoryStore{}, Trust: &trustBundles{}, Name: servingName, DNSNames: []string{servingDNSName},
	})
	require.NoError(t, err)
	_, err = s.GetCertificate(&tls.ClientHelloInfo{})
	assert.Error(t, err)
}

func mustIssue(t *testing.T, c *clock) *tls.Certificate {
	t.Helper()
	issued, err := certificate.Issue("other", []string{servingDNSName}, c.Now(), time.Hour)
	require.NoError(t, err)
	return issued
}

// pairPEM is issued as the Secret holds a pair.
func pairPEM(t *testing.T, issued *tls.Certificate) replicaserving.Pair {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(issued.PrivateKey)
	require.NoError(t, err)
	return replicaserving.Pair{
		Certificate: certificate.Bundle(issued),
		Key:         pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
	}
}
