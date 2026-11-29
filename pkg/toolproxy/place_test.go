package toolproxy_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	toolproxyapi "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// clock is a clock a test moves.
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

// memoryPlace is a place held in memory: its bots' tools and their credentials. It is the proxy's
// Place.
type memoryPlace struct {
	mu      sync.Mutex
	bots    map[string]toolproxy.Bot
	tools   map[string]map[string]toolproxy.Tool
	secrets map[[2]string]string
	// toolReads counts the place's reads, so a test sees what the proxy read.
	toolReads int
}

func (m *memoryPlace) set(bot toolproxy.Bot, tools map[string]toolproxy.Tool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bots == nil {
		m.bots, m.tools = map[string]toolproxy.Bot{}, map[string]map[string]toolproxy.Tool{}
	}
	m.bots[bot.UID], m.tools[bot.UID] = bot, maps.Clone(tools)
}

// add adds tool to the bot of uid, held already, beside its others.
func (m *memoryPlace) add(uid string, tool toolproxy.Tool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tools[uid][tool.Name] = tool
}

func (m *memoryPlace) remove(uid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.bots, uid)
	delete(m.tools, uid)
	maps.DeleteFunc(m.secrets, func(key [2]string, _ string) bool { return key[0] == uid })
}

func (m *memoryPlace) setSecret(uid, tool, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.secrets == nil {
		m.secrets = map[[2]string]string{}
	}
	if value == "" {
		delete(m.secrets, [2]string{uid, tool})
		return
	}
	m.secrets[[2]string{uid, tool}] = value
}

func (m *memoryPlace) Tool(_ context.Context, bot toolproxy.Bot, name string) (toolproxy.Tool, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolReads++
	held, ok := m.bots[bot.UID]
	if !ok || held != bot {
		return toolproxy.Tool{}, "", toolproxy.ErrUnknown
	}
	tool, ok := m.tools[bot.UID][name]
	if !ok {
		return toolproxy.Tool{}, "", toolproxy.ErrUnknown
	}
	if tool.Mode != toolproxy.ModeSecretRef {
		return tool, "", nil
	}
	return tool, m.secrets[[2]string{bot.UID, name}], nil
}

// The connector's Pod, which the place holds live.
const (
	connectorNamespace = "garam-bot-system"
	connectorPod       = "garam-bot-connector-0"
	connectorPodUID    = "connector-pod-uid"
)

// jwtIssuers issues ES256 credentials naming an issuer, as a cluster's projected ServiceAccount tokens
// do, each bound to the connector's Pod, and is the place's Keys and Pods.
type jwtIssuers struct {
	key *ecdsa.PrivateKey
	now func() time.Time

	mu sync.Mutex
	// keysUnread and podsUnread fail the reads, and gone answers the connector's Pod as not live.
	keysUnread, podsUnread, gone bool
	keyReads, podReads           int
	// holdKeys and holdPods hold each read of the keys or a Pod until hold is closed, or the read's
	// context ends, and tell entered that one is held.
	holdKeys, holdPods bool
	hold, entered      chan struct{}
}

// wait holds a read where held says so.
func (j *jwtIssuers) wait(ctx context.Context, held func() bool) error {
	j.mu.Lock()
	hold, entered, on := j.hold, j.entered, held()
	j.mu.Unlock()
	if !on {
		return nil
	}
	select {
	case entered <- struct{}{}:
	default:
	}
	select {
	case <-hold:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (j *jwtIssuers) issue(issuer, audience string, issuedAt time.Time, life time.Duration, also ...string) (string, error) {
	if audience == "" {
		audience = toolproxyapi.Audience
	}
	if life == 0 {
		life = 10 * time.Minute
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: j.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "place"))
	if err != nil {
		return "", err
	}
	namespace, _, _ := strings.Cut(strings.TrimPrefix(issuer, "system:serviceaccount:"), ":")
	return jwt.Signed(signer).Claims(jwt.Claims{
		Subject: issuer, Audience: append(jwt.Audience{audience}, also...),
		IssuedAt: jwt.NewNumericDate(issuedAt), Expiry: jwt.NewNumericDate(issuedAt.Add(life)),
	}).Claims(map[string]any{"kubernetes.io": map[string]any{
		"namespace": namespace, "pod": map[string]any{"name": connectorPod, "uid": connectorPodUID},
	}}).Serialize()
}

func (j *jwtIssuers) Keys(ctx context.Context) (jose.JSONWebKeySet, error) {
	if err := j.wait(ctx, func() bool { return j.holdKeys }); err != nil {
		return jose.JSONWebKeySet{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.keyReads++
	if j.keysUnread {
		return jose.JSONWebKeySet{}, errors.New("the API server's keys could not be read")
	}
	return jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &j.key.PublicKey, KeyID: "place", Algorithm: string(jose.ES256), Use: "sig"},
	}}, nil
}

func (j *jwtIssuers) PodLive(ctx context.Context, namespace, name, uid string) (bool, error) {
	if err := j.wait(ctx, func() bool { return j.holdPods }); err != nil {
		return false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.podReads++
	if j.podsUnread {
		return false, errors.New("the API server is unreachable")
	}
	return !j.gone && namespace == connectorNamespace && name == connectorPod && uid == connectorPodUID, nil
}
