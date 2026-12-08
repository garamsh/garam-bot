package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
)

const testOrigin = "https://place.test"

// onePlace is a place of one host instance and one assigned Bot, whose identity a test changes.
type onePlace struct {
	Service
	key *ecdsa.PrivateKey
	// uid is the assigned Bot's, empty where the instance is assigned none.
	uid     string
	stopped bool
}

func (p *onePlace) Trust() (string, jose.JSONWebKeySet) {
	return "place", jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &p.key.PublicKey, KeyID: "k"}}}
}

func (p *onePlace) Resolve(subject string) (AccessSession, error) {
	if p.stopped {
		return AccessSession{}, ErrNoHost
	}
	return AccessSession{Pin: subject, Place: p, Assigned: func(string) (string, bool) { return p.uid, p.uid != "" }}, nil
}

func (p *onePlace) AccessBot(name string) (AccessBot, bool, error) {
	if p.Service != nil {
		return p.Service.AccessBot(name)
	}
	return AccessBot{
		UID: p.uid, Harness: "claude-code",
		Attachments: []declaration.WorkspaceAttachment{{Name: "main", Template: &declaration.WorkspaceTemplate{Class: "standard", Lifetime: declaration.LifetimeBot}}},
	}, p.uid != "", nil
}

func (p *onePlace) WorkspaceClass(name string) (declaration.WorkspaceClassSpec, bool) {
	if p.Service != nil {
		return p.Service.WorkspaceClass(name)
	}
	one := resource.MustParse("1Gi")
	return declaration.WorkspaceClassSpec{Provider: "container", Resources: declaration.WorkspaceResources{
		CPU: resource.MustParse("1"), Memory: one, Disk: one,
	}}, true
}

func (p *onePlace) EgressRules(name string) ([]workspace.EgressRule, []string, error) {
	if p.Service != nil {
		return p.Service.EgressRules(name)
	}

	return nil, nil, nil
}

func (p *onePlace) SetEgressRemade(name string) {
	if p.Service != nil {
		p.Service.SetEgressRemade(name)
	}
}

func (p *onePlace) Place() v1alpha1.Place                 { return v1alpha1.Place{ID: "pc"} }
func (p *onePlace) PutWorkspace(v1alpha1.Workspace) error { return nil }

// faultyProvider is workspacefake whose Create and Get a test makes fail or hang.
type faultyProvider struct {
	*workspacefake.Provider
	create error
	get    map[workspace.Name]error
	// hang names the workspace whose Get answers only once its context ends.
	hang workspace.Name
}

func (p *faultyProvider) Create(ctx context.Context, name workspace.Name, spec workspace.Spec) (workspace.Workspace, bool, error) {
	if p.create != nil {
		return workspace.Workspace{}, false, p.create
	}
	return p.Provider.Create(ctx, name, spec)
}

func (p *faultyProvider) Get(ctx context.Context, name workspace.Name) (workspace.Workspace, error) {
	if name == p.hang {
		<-ctx.Done()
		return workspace.Workspace{}, ctx.Err()
	}
	if err := p.get[name]; err != nil {
		return workspace.Workspace{}, err
	}
	return workspace.Workspace{Status: workspace.Status{Phase: workspace.PhaseRunning}}, nil
}

func newTestAccess(t *testing.T, log *bytes.Buffer) (*accessServer, *onePlace, *faultyProvider) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	place := &onePlace{key: key, uid: "first"}
	provider := &faultyProvider{Provider: workspacefake.New(workspace.Capabilities{Labels: true})}
	server, err := NewAccessServer(AccessOptions{
		Places: place, Origin: testOrigin, Logger: slog.New(slog.NewTextHandler(log, nil)),
		Workspaces: WorkspaceProvider{Name: "container", Provider: provider, Images: map[string]string{
			"claude-code": "registry.example/claude-code@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		}},
	})
	require.NoError(t, err)
	return server.(*accessServer), place, provider
}

// acquire sends the Bot's acquire as the host instance, proven by key.
func acquire(t *testing.T, s *accessServer, place *onePlace, key *ecdsa.PrivateKey) (int, access.Code) {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: place.key}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
	require.NoError(t, err)
	now := time.Now()
	credential, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: "place", Subject: "child-1", Audience: jwt.Audience{WorkspaceAudience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Minute)),
	}).Serialize()
	require.NoError(t, err)
	prover, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	require.NoError(t, err)
	path := access.WorkspacesPath + "main"
	digest := sha256.Sum256([]byte(credential))
	claims, err := json.Marshal(map[string]any{
		"htm": http.MethodPut, "htu": testOrigin + path, "iat": now.Unix(), "jti": rand.Text(),
		"ath": base64.RawURLEncoding.EncodeToString(digest[:]),
	})
	require.NoError(t, err)
	signed, err := prover.Sign(claims)
	require.NoError(t, err)
	proof, err := signed.CompactSerialize()
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPut, testOrigin+path, nil)
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set("DPoP", proof)
	request.Header.Set(access.HeaderBot, "ada")
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	var body access.ErrorBody
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	return response.Code, body.Error
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

func TestAccessServer_DropsAPinWithTheBotItWasHeldFor(t *testing.T) {
	s, place, _ := newTestAccess(t, &bytes.Buffer{})
	first := newKey(t)
	status, _ := acquire(t, s, place, first)
	require.Equal(t, http.StatusOK, status)
	_, code := acquire(t, s, place, newKey(t))
	require.Equal(t, access.CodeInvalidKey, code, "PIN-1: another key of the same Bot")

	place.uid = "remade"
	status, _ = acquire(t, s, place, newKey(t))
	assert.Equal(t, http.StatusOK, status, "a Bot made again on the same instance")

	place.uid = ""
	s.forgetEnded()
	assert.Empty(t, s.auth.pins, "PIN-1: a Bot no longer assigned")
	assert.Empty(t, s.botLimits)
	place.uid = "remade"
	status, _ = acquire(t, s, place, newKey(t))
	assert.Equal(t, http.StatusOK, status, "a Bot stopped and resumed")

	place.stopped = true
	s.forgetEnded()
	assert.Empty(t, s.auth.pins, "PIN-1: an instance that no longer exists")
	assert.Empty(t, s.auth.limits)
}

func TestAccessServer_LogsAProvidersFailureAtError(t *testing.T) {
	var log bytes.Buffer
	s, place, provider := newTestAccess(t, &log)
	provider.create = errors.New("the engine's socket refused")

	status, _ := acquire(t, s, place, newKey(t))

	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Contains(t, log.String(), "level=ERROR")
	assert.Contains(t, log.String(), "the engine's socket refused")
}

func TestAccessServer_ClosesOnlyTheDialsOfAWorkspaceTheProviderSaysStopped(t *testing.T) {
	s, _, provider := newTestAccess(t, &bytes.Buffer{})
	provider.get = map[workspace.Name]error{"gone": workspace.ErrNotFound, "unread": errors.New("the engine is busy")}
	provider.hang = "stalled"
	s.providerTimeout = 10 * time.Millisecond
	open := map[workspace.Name]net.Conn{}
	for _, name := range []workspace.Name{"gone", "unread", "stalled", "running"} {
		d := &dialed{pin: string(name), workspace: name}
		require.NoError(t, s.dials.reserve(d))
		near, far := net.Pipe()
		require.True(t, s.dials.attach(d, near))
		open[name] = far
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.closeStopped(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a provider call had no time limit")
	}

	var left []workspace.Name
	for _, d := range s.dials.snapshot() {
		left = append(left, d.workspace)
	}
	assert.ElementsMatch(t, []workspace.Name{"unread", "stalled", "running"}, left)
}

// placeOwnedAccess is a server of a place whose network is on, with the place's Bot "ada" put through
// the real service, declaring egress where egress is set. public is the provider that has the
// network, and isolated the one beside it that has none.
func placeOwnedAccess(t *testing.T, egress bool) (s *accessServer, place *onePlace, public, isolated workspace.Provider, svc Service) {
	t.Helper()

	return placeOwnedAccessWith(t, egress, resolveEgressHost, time.Now)
}

// placeOwnedAccessWith is placeOwnedAccess with the resolver and the clock named.
func placeOwnedAccessWith(t *testing.T, egress bool, resolver func(string) ([]netip.Addr, error), now func() time.Time) (s *accessServer, place *onePlace, public, isolated workspace.Provider, svc Service) {
	t.Helper()
	s, place, _ = newTestAccess(t, &bytes.Buffer{})
	public = workspacefake.New(workspace.Capabilities{Labels: true, PublicNetwork: true, Egress: true})
	isolated = workspacefake.New(workspace.Capabilities{Labels: true})
	s.workspace.Provider = routed{public: public, isolated: isolated}
	s.workspace.Isolated = isolated
	dir := t.TempDir()
	svc, err := NewService(Options{
		StateDir: filepath.Join(dir, "state"), DeclarationsDir: filepath.Join(dir, "declarations"),
		BindingsDir: filepath.Join(dir, "bindings"), WorkspaceNetwork: true,
		WorkspaceProviderName: "container",
		WorkspaceImages:       map[string]string{"claude-code": "registry.example/claude-code@sha256:0000"},
		EgressResolver:        resolver, Now: now,
	})
	require.NoError(t, err)
	place.Service = svc
	_, _, err = svc.PutObject(v1alpha1.KindWorkspaceClass, "standard", []byte(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"WorkspaceClass",`+
		`"metadata":{"name":"standard"},"spec":{"provider":"container","resources":{"cpu":"1","memory":"1Gi","disk":"1Gi"}}}`), Precondition{})
	require.NoError(t, err)
	putAda(t, svc, egress)
	held, ok, err := svc.AccessBot("ada")
	require.NoError(t, err)
	require.True(t, ok)
	place.uid = held.UID
	return s, place, public, isolated, svc
}

// resolveEgressHost resolves the egress hosts the tests declare, so no test reaches DNS.
func resolveEgressHost(host string) ([]netip.Addr, error) {
	switch host {
	case "example.com":
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	case "other.example":
		return []netip.Addr{netip.MustParseAddr("93.184.216.35")}, nil
	case "private.example":
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}

	return nil, fmt.Errorf("the test has no address for %s", host)
}

func putAda(t *testing.T, svc Service, egress bool) {
	t.Helper()
	permissions := ""
	if egress {
		permissions = `,"permissions":{"egress":[{"host":"example.com"}]}`
	}
	_, _, err := svc.PutObject(v1alpha1.KindBot, "ada", []byte(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"ada"},`+
		`"spec":{"persona":{"role":"Helper"},"agent":{"harness":"claude-code"},`+
		`"workspaces":[{"name":"main","template":{"class":"standard","lifetime":"Bot"}}]`+permissions+`}}`), Precondition{})
	require.NoError(t, err)
}

func madeBy(t *testing.T, provider workspace.Provider) int {
	t.Helper()
	made, err := provider.List(t.Context())
	require.NoError(t, err)
	return len(made)
}

// A Bot that declares no permissions.egress has no network where the place's is on, and one that
// declares it has the place's: the workspace is the intersection of what the Bot and the place give.
func TestAccessServer_GivesTheNetworkOfAPlaceOnlyToABotThatDeclaresEgress(t *testing.T) {
	for name, declares := range map[string]bool{"declares no egress": false, "declares egress": true} {
		t.Run(name, func(t *testing.T) {
			s, place, public, isolated, _ := placeOwnedAccess(t, declares)
			status, code := acquire(t, s, place, newKey(t))
			require.Equal(t, http.StatusOK, status, "refused with %q", code)
			assert.Equal(t, map[bool]int{true: 1, false: 0}[declares], madeBy(t, public), "the provider whose network is on")
			assert.Equal(t, map[bool]int{true: 0, false: 1}[declares], madeBy(t, isolated), "the provider whose network is off")
		})
	}
}

func TestAccessServer_MakesAgainTheWorkspaceOfABotWhoseEgressDeclarationChanged(t *testing.T) {
	s, place, public, isolated, svc := placeOwnedAccess(t, true)
	key := newKey(t)
	status, _ := acquire(t, s, place, key)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 1, madeBy(t, public))

	putAda(t, svc, false)
	status, _ = acquire(t, s, place, key)
	require.Equal(t, http.StatusOK, status)
	assert.Zero(t, madeBy(t, public), "the workspace that had the network is gone")
	assert.Equal(t, 1, madeBy(t, isolated))
}

// putBotWithEgressHosts replaces the place's Bot "ada" with one declaring the given egress hosts.
func putBotWithEgressHosts(t *testing.T, svc Service, hosts ...string) {
	t.Helper()
	egress := ""
	for i, host := range hosts {
		if i > 0 {
			egress += ","
		}
		egress += fmt.Sprintf(`{"host":%q}`, host)
	}
	_, _, err := svc.PutObject(v1alpha1.KindBot, "ada", []byte(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"ada"},`+
		`"spec":{"persona":{"role":"Helper"},"agent":{"harness":"claude-code"},`+
		`"workspaces":[{"name":"main","template":{"class":"standard","lifetime":"Bot"}}],"permissions":{"egress":[`+egress+`]}}}`), Precondition{})
	require.NoError(t, err)
}

// The workspace's spec names the addresses the Bot's declared hosts resolve to, and only those.
func TestAccessServer_WritesTheResolvedEgressIntoTheSpec(t *testing.T) {
	s, place, public, isolated, _ := placeOwnedAccess(t, true)

	status, code := acquire(t, s, place, newKey(t))
	require.Equal(t, http.StatusOK, status, "refused with %q", code)
	made, err := public.List(t.Context())
	require.NoError(t, err)
	require.Len(t, made, 1)
	assert.Equal(t, []workspace.EgressRule{{Prefix: netip.MustParsePrefix("93.184.216.34/32"), Protocol: workspace.ProtocolTCP}}, made[0].Spec.Egress)
	assert.Zero(t, madeBy(t, isolated))
}

// A Bot whose every declared host is outside the place's rule acquires nothing, rather than a
// workspace with the place's whole network.
func TestAccessServer_AcquiresNothingWhereEveryDeclaredHostIsOutsideThePlacesRule(t *testing.T) {
	s, place, public, isolated, svc := placeOwnedAccess(t, true)
	putBotWithEgressHosts(t, svc, "private.example")

	status, code := acquire(t, s, place, newKey(t))
	assert.Equal(t, http.StatusServiceUnavailable, status, "refused with %q", code)
	assert.Zero(t, madeBy(t, public))
	assert.Zero(t, madeBy(t, isolated))
}

// A Bot whose declared hosts change has its workspace made again with the new egress rather than
// refused forever, and its condition says the workspace was remade.
func TestAccessServer_RemakesTheWorkspaceWhenTheDeclaredHostsChange(t *testing.T) {
	s, place, public, isolated, svc := placeOwnedAccess(t, true)
	key := newKey(t)

	status, code := acquire(t, s, place, key)
	require.Equal(t, http.StatusOK, status, "refused with %q", code)
	require.Equal(t, 1, madeBy(t, public))

	putBotWithEgressHosts(t, svc, "other.example")
	status, code = acquire(t, s, place, key)
	require.Equal(t, http.StatusOK, status, "refused with %q", code)
	assert.Equal(t, 1, madeBy(t, public), "the workspace is remade, not added")
	assert.Zero(t, madeBy(t, isolated))

	made, err := public.List(t.Context())
	require.NoError(t, err)
	require.Len(t, made, 1)
	assert.Equal(t, []workspace.EgressRule{{Prefix: netip.MustParsePrefix("93.184.216.35/32"), Protocol: workspace.ProtocolTCP}}, made[0].Spec.Egress, "the remade workspace carries the new egress")

	entry, err := svc.Object(v1alpha1.KindBot, "ada")
	require.NoError(t, err)
	assert.Contains(t, string(entry.Object), "the workspace was remade for the change")
}

// A host that does not resolve waits: the daemon acquires no workspace while it fails, and starts
// the Bot once the resolver answers and the backoff has passed.
func TestAccessServer_StartsTheBotOnceADeclaredHostResolves(t *testing.T) {
	var resolves atomic.Bool
	resolver := func(host string) ([]netip.Addr, error) {
		if host != "flaky.example" {
			return resolveEgressHost(host)
		}
		if !resolves.Load() {
			return nil, errors.New("no such host")
		}

		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	now := time.Now()
	s, place, public, isolated, svc := placeOwnedAccessWith(t, true, resolver, func() time.Time { return now })
	putBotWithEgressHosts(t, svc, "flaky.example")
	key := newKey(t)

	status, code := acquire(t, s, place, key)
	require.Equal(t, http.StatusServiceUnavailable, status, "refused with %q", code)
	assert.Zero(t, madeBy(t, public))
	assert.Zero(t, madeBy(t, isolated))

	// The resolver answers, and a later acquire, past the backoff, starts the Bot.
	resolves.Store(true)
	now = now.Add(10 * time.Minute)
	status, code = acquire(t, s, place, key)
	require.Equal(t, http.StatusOK, status, "refused with %q", code)
	assert.Equal(t, 1, madeBy(t, public))
	assert.Zero(t, madeBy(t, isolated))
}
