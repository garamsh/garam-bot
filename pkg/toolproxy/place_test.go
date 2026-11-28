package toolproxy_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"maps"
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
// Bots and its Secrets.
type memoryPlace struct {
	mu      sync.Mutex
	bots    map[string]toolproxy.Bot
	tools   map[string]map[string]toolproxy.Tool
	secrets map[[2]string]string
	// reads counts the calls of each port, so a test sees what the proxy read.
	toolReads, secretReads int
}

func (m *memoryPlace) set(bot toolproxy.Bot, tools map[string]toolproxy.Tool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bots == nil {
		m.bots, m.tools = map[string]toolproxy.Bot{}, map[string]map[string]toolproxy.Tool{}
	}
	m.bots[bot.UID], m.tools[bot.UID] = bot, maps.Clone(tools)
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

func (m *memoryPlace) Tool(_ context.Context, bot toolproxy.Bot, name string) (toolproxy.Tool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.toolReads++
	held, ok := m.bots[bot.UID]
	if !ok || held != bot {
		return toolproxy.Tool{}, toolproxy.ErrUnknown
	}
	tool, ok := m.tools[bot.UID][name]
	if !ok {
		return toolproxy.Tool{}, toolproxy.ErrUnknown
	}
	return tool, nil
}

func (m *memoryPlace) Credential(_ context.Context, bot toolproxy.Bot, tool string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secretReads++
	value, ok := m.secrets[[2]string{bot.UID, tool}]
	if !ok {
		return "", toolproxy.ErrNoCredential
	}
	return value, nil
}

// jwtIssuers issues and verifies ES256 credentials naming an issuer, as a cluster's projected
// ServiceAccount tokens do, under ISS-1's rules.
type jwtIssuers struct {
	key *ecdsa.PrivateKey
	now func() time.Time
}

func (j *jwtIssuers) issue(issuer, audience string, issuedAt time.Time, life time.Duration, also ...string) (string, error) {
	if audience == "" {
		audience = toolproxyapi.Audience
	}
	if life == 0 {
		life = 10 * time.Minute
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: j.key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(jwt.Claims{
		Subject: issuer, Audience: append(jwt.Audience{audience}, also...),
		IssuedAt: jwt.NewNumericDate(issuedAt), Expiry: jwt.NewNumericDate(issuedAt.Add(life)),
	}).Serialize()
}

func (j *jwtIssuers) Verify(_ context.Context, credential string) (string, error) {
	parsed, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", toolproxy.ErrCredential
	}
	var claims jwt.Claims
	if err := parsed.Claims(&j.key.PublicKey, &claims); err != nil {
		return "", toolproxy.ErrCredential
	}
	now := j.now()
	if len(claims.Audience) != 1 {
		return "", toolproxy.ErrCredential
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{AnyAudience: jwt.Audience{toolproxyapi.Audience}, Time: now}, toolproxyapi.CredentialLeeway); err != nil {
		return "", toolproxy.ErrCredential
	}
	if claims.IssuedAt == nil || claims.Expiry == nil || !now.Before(claims.Expiry.Time()) ||
		claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > toolproxyapi.MaxTokenLife {
		return "", toolproxy.ErrCredential
	}
	return claims.Subject, nil
}

// unreadIssuers is an Issuers that cannot tell.
type unreadIssuers struct{}

func (unreadIssuers) Verify(context.Context, string) (string, error) {
	return "", errors.New("the API server's keys could not be read")
}
