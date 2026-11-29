package toolproxyfake_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1/toolproxyfake"
)

// issuer is the one issuer the reference serves.
const issuer = "system:serviceaccount:garam-bot-system:garam-bot-connector"

// clock is a clock the suite moves.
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

func TestReference(t *testing.T) {
	conformance.Run(t, conformance.Subject{Start: start})
}

// start serves a reference proxy over the place the suite gives, each surface on a TLS listener of
// its own (T-2).
func start(t *testing.T, place conformance.Place) *conformance.Proxy {
	signing, err := toolproxyfake.NewKey()
	require.NoError(t, err)
	placeKey, err := toolproxyfake.NewKey()
	require.NoError(t, err)
	foreignKey, err := toolproxyfake.NewKey()
	require.NoError(t, err)
	credentials := &toolproxyfake.Credentials{Key: placeKey}
	foreign := &toolproxyfake.Credentials{Key: foreignKey}
	bots := &toolproxyfake.Place{}
	now := &clock{now: time.Now()}
	limits := conformance.Limits{BotBurst: 5, IssuerBurst: 20}
	config := toolproxyfake.Config{
		Place: bots, Roots: place.Roots, SigningKey: signing, Credentials: credentials, Issuers: []string{issuer},
		Allowed: place.Allowed, HeaderTimeout: place.HeaderTimeout,
		Now: now.Now, BotBurst: limits.BotBurst, BotEvery: 2 * time.Second, IssuerBurst: limits.IssuerBurst, IssuerEvery: time.Second,
	}
	var proxy atomic.Pointer[toolproxyfake.Proxy]
	restart := func() error {
		p, err := toolproxyfake.New(config)
		if err == nil {
			proxy.Store(p)
		}
		return err
	}
	require.NoError(t, restart())
	tools := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.Load().ToolSurface().ServeHTTP(w, r)
	}))
	t.Cleanup(tools.Close)
	issue := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.Load().IssueSurface().ServeHTTP(w, r)
	}))
	t.Cleanup(issue.Close)
	return &conformance.Proxy{
		ToolBase: tools.URL, IssueBase: issue.URL, Client: tools.Client(), HeaderTimeout: place.HeaderTimeout,
		Credential: func(o conformance.CredentialOptions) (string, error) {
			named, by := issuer, credentials
			if o.Issuer != "" {
				named = o.Issuer
			}
			if o.Foreign {
				by = foreign
			}
			options := toolproxyfake.CredentialOptions{Audience: o.Audience, Life: o.Life, IssuedAt: now.Now().Add(o.Shift)}
			if o.AlsoAudience != "" {
				options.Also = []string{o.AlsoAudience}
			}
			if o.Expired {
				options.IssuedAt, options.Life = now.Now().Add(-20*time.Minute), 10*time.Minute
			}
			return by.Issue(named, now.Now(), options)
		},
		SetBot: func(b conformance.Bot) {
			held := toolproxyfake.Bot{Namespace: b.Namespace, Name: b.Name, UID: b.UID, Tools: map[string]toolproxyfake.Tool{}}
			for _, tool := range b.Tools {
				declared := toolproxyfake.Tool{Name: tool.Name, Server: tool.Server, Secret: tool.Secret != ""}
				if tool.Federated != nil {
					declared.Federated = &toolproxyfake.Federated{
						TokenURL: tool.Federated.TokenURL, Audience: tool.Federated.Audience, Scope: tool.Federated.Scope,
					}
				}
				held.Tools[tool.Name] = declared
				bots.SetSecret(b.UID, tool.Name, tool.Secret)
			}
			bots.Set(held)
		},
		RemoveBot: bots.Remove,
		SetSecret: bots.SetSecret,
		Restart:   restart,
		Advance:   now.advance,
		Limits:    limits,
	}
}
