package toolproxy_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// connector is the one issuer the proxy under test serves.
const connector = "system:serviceaccount:garam-bot-system:garam-bot-connector"

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

// TestProxy_PassesInterface8sSuite runs interface 8's suite against the proxy over a place held in
// memory, each surface served on a TLS listener of its own.
func TestProxy_PassesInterface8sSuite(t *testing.T) {
	conformance.Run(t, conformance.Subject{Start: func(t *testing.T, place conformance.Place) *conformance.Proxy {
		clock := &clock{now: time.Now()}
		bots := &memoryPlace{}
		issuers := &jwtIssuers{key: newKey(t), now: clock.Now}
		foreign := &jwtIssuers{key: newKey(t), now: clock.Now}
		limits := conformance.Limits{BotBurst: 5, IssuerBurst: 20}
		config := toolproxy.Config{
			Place: bots, Keys: issuers, Pods: issuers, Issuer: connector, SigningKey: newKey(t),
			Roots: place.Roots, Allowed: place.Allowed, HeaderTimeout: place.HeaderTimeout,
			Now: clock.Now, BotBurst: limits.BotBurst, BotEvery: 2 * time.Second, IssuerBurst: limits.IssuerBurst, IssuerEvery: time.Second,
		}
		var proxy atomic.Pointer[toolproxy.Proxy]
		restart := func() error {
			p, err := toolproxy.New(config)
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
				by, named := issuers, connector
				if o.Foreign {
					by = foreign
				}
				if o.Issuer != "" {
					named = o.Issuer
				}
				issuedAt, life := clock.Now().Add(o.Shift), o.Life
				if o.Expired {
					issuedAt, life = issuedAt.Add(-20*time.Minute), 10*time.Minute
				}
				var also []string
				if o.AlsoAudience != "" {
					also = []string{o.AlsoAudience}
				}
				return by.issue(named, o.Audience, issuedAt, life, also...)
			},
			SetBot: func(b conformance.Bot) {
				tools := map[string]toolproxy.Tool{}
				for _, declared := range b.Tools {
					server, err := url.Parse(declared.Server)
					require.NoError(t, err)
					tool := toolproxy.Tool{Name: declared.Name, Server: server}
					switch {
					case declared.Secret != "":
						tool.Mode = toolproxy.ModeSecretRef
					case declared.Federated != nil:
						tokenURL, err := url.Parse(declared.Federated.TokenURL)
						require.NoError(t, err)
						tool.Mode = toolproxy.ModeFederated
						tool.Federated = toolproxy.Federated{TokenURL: tokenURL, Audience: declared.Federated.Audience, Scope: declared.Federated.Scope}
					}
					tools[declared.Name] = tool
					bots.setSecret(b.UID, declared.Name, declared.Secret)
				}
				bots.set(toolproxy.Bot{Namespace: b.Namespace, Name: b.Name, UID: b.UID}, tools)
			},
			RemoveBot: bots.remove,
			SetSecret: bots.setSecret,
			Restart:   restart,
			Advance:   clock.advance,
			Limits:    limits,
		}
	}})
}
