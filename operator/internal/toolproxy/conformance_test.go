package toolproxy_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1/conformance"
	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
	credentialkube "github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
	"github.com/garamsh/garam-bot/operator/internal/toolproxy"
	toolkube "github.com/garamsh/garam-bot/operator/internal/toolproxy/kube"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

const (
	apiIssuer        = "https://kubernetes.default.svc"
	proxyNamespace   = "garam-tool-proxy"
	releaseNamespace = "garam-system"
	connectorAccount = "garam-connector"
	connectorPod     = "garam-connector-0"
	connectorPodUID  = "connector-pod-uid"
	serviceAccounts  = "system:serviceaccount:"
)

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

// apiKeys are the API server's one ServiceAccount token key.
type apiKeys struct{ key *ecdsa.PrivateKey }

func (k apiKeys) Keys(context.Context) (issuercredential.Issuer, error) {
	return issuercredential.Issuer{URL: apiIssuer, Keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &k.key.PublicKey, KeyID: "api", Algorithm: string(jose.ES256), Use: "sig"},
	}}}, nil
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return key
}

// TestCluster_PassesInterface8sSuite runs interface 8's suite against pkg/toolproxy over the cluster's
// place as this package and its kube sub-package give it: the connector's projected token checked
// against the API server's keys and a live Pod of the connector's ServiceAccount, and each Bot read from
// the tool Secret the manager writes, over a fake API server.
func TestCluster_PassesInterface8sSuite(t *testing.T) {
	conformance.Run(t, conformance.Subject{Start: startCluster})
}

func startCluster(t *testing.T, place conformance.Place) *conformance.Proxy {
	now := &clock{now: time.Now()}
	apiKey, foreignKey, signing := newKey(t), newKey(t), newKey(t)
	client := fake.NewClientset(&corev1.Pod{
		Namespace: releaseNamespace, Name: connectorPod, UID: types.UID(connectorPodUID),
		Spec:   corev1.PodSpec{ServiceAccountName: connectorAccount},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	})
	limits := conformance.Limits{BotBurst: 5, IssuerBurst: 20}
	config := proxy.Config{
		Place:      toolkube.ToolSecrets{Kube: client, Namespace: proxyNamespace},
		Keys:       toolproxy.Keys{APIServer: apiKeys{apiKey}},
		Pods:       toolproxy.Pods{Pods: credentialkube.Pods{Kube: client}, ServiceAccount: connectorAccount},
		Issuer:     serviceAccounts + releaseNamespace + ":" + connectorAccount,
		SigningKey: signing, Roots: place.Roots, Allowed: place.Allowed, HeaderTimeout: place.HeaderTimeout, Now: now.Now,
		BotBurst: limits.BotBurst, BotEvery: 2 * time.Second, IssuerBurst: limits.IssuerBurst, IssuerEvery: time.Second,
	}
	var served atomic.Pointer[proxy.Proxy]
	restart := func() error {
		p, err := proxy.New(config)
		if err == nil {
			served.Store(p)
		}
		return err
	}
	require.NoError(t, restart())
	tools := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Load().ToolSurface().ServeHTTP(w, r)
	}))
	t.Cleanup(tools.Close)
	issue := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Load().IssueSurface().ServeHTTP(w, r)
	}))
	t.Cleanup(issue.Close)
	secrets := &toolSecrets{t: t, kube: client}
	return &conformance.Proxy{
		ToolBase: tools.URL, IssueBase: issue.URL, Client: tools.Client(), HeaderTimeout: place.HeaderTimeout,
		Credential: func(o conformance.CredentialOptions) (string, error) {
			key := apiKey
			if o.Foreign {
				key = foreignKey
			}
			return projected(key, now.Now(), o)
		},
		SetBot:    secrets.setBot,
		RemoveBot: secrets.remove,
		SetSecret: secrets.setCredential,
		Restart:   restart,
		Advance:   now.advance,
		Limits:    limits,
	}
}

// projected is a projected ServiceAccount token as the API server signs one with key, of the
// connector's ServiceAccount and Pod unless o names another issuer, shaped as o asks.
func projected(key *ecdsa.PrivateKey, now time.Time, o conformance.CredentialOptions) (string, error) {
	sub := serviceAccounts + releaseNamespace + ":" + connectorAccount
	if o.Issuer != "" {
		sub = o.Issuer
	}
	namespace, account, _ := strings.Cut(strings.TrimPrefix(sub, serviceAccounts), ":")
	audience := jwt.Audience{interface8.Audience}
	if o.Audience != "" {
		audience = jwt.Audience{o.Audience}
	}
	if o.AlsoAudience != "" {
		audience = append(audience, o.AlsoAudience)
	}
	issued, life := now.Add(o.Shift), o.Life
	if life == 0 {
		life = 10 * time.Minute
	}
	if o.Expired {
		issued, life = now.Add(-20*time.Minute), 10*time.Minute
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "api"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: apiIssuer, Subject: sub, Audience: audience,
		IssuedAt: jwt.NewNumericDate(issued), NotBefore: jwt.NewNumericDate(issued), Expiry: jwt.NewNumericDate(issued.Add(life)),
	}).Claims(map[string]any{"kubernetes.io": map[string]any{
		"namespace": namespace, "pod": map[string]any{"name": connectorPod, "uid": connectorPodUID},
		"serviceaccount": map[string]any{"name": account},
	}}).Serialize()
}

// toolSecrets writes each bot the suite places as the manager writes its tool Secret.
type toolSecrets struct {
	t    *testing.T
	kube kubernetes.Interface
}

func (s *toolSecrets) setBot(b conformance.Bot) {
	held := toolsecret.Bot{Namespace: b.Namespace, Name: b.Name, UID: b.UID, Tools: []toolsecret.Tool{}}
	credentials := map[string]string{}
	for _, tool := range b.Tools {
		written := toolsecret.Tool{Name: tool.Name, Server: tool.Server, Mode: toolsecret.ModeGaram}
		switch {
		case tool.Secret != "":
			written.Mode = toolsecret.ModeSecretRef
			credentials[tool.Name] = tool.Secret
		case tool.Federated != nil:
			written.Mode = toolsecret.ModeFederated
			written.TokenURL, written.Audience, written.Scope = tool.Federated.TokenURL, tool.Federated.Audience, tool.Federated.Scope
		}
		held.Tools = append(held.Tools, written)
	}
	s.write(held, credentials)
}

func (s *toolSecrets) remove(uid string) {
	err := s.kube.CoreV1().Secrets(proxyNamespace).Delete(context.Background(), toolsecret.Name(uid), metav1.DeleteOptions{})
	require.NoError(s.t, err)
}

func (s *toolSecrets) setCredential(uid, tool, value string) {
	secret, err := s.kube.CoreV1().Secrets(proxyNamespace).Get(context.Background(), toolsecret.Name(uid), metav1.GetOptions{})
	require.NoError(s.t, err)
	held, credentials, err := toolsecret.Decode(secret.Data)
	require.NoError(s.t, err)
	if value == "" {
		delete(credentials, tool)
	} else {
		credentials[tool] = value
	}
	s.write(held, credentials)
}

func (s *toolSecrets) write(held toolsecret.Bot, credentials map[string]string) {
	data, err := toolsecret.Encode(held, credentials)
	require.NoError(s.t, err)
	secrets := s.kube.CoreV1().Secrets(proxyNamespace)
	secret := &corev1.Secret{
		Namespace: proxyNamespace, Name: toolsecret.Name(held.UID), Labels: toolsecret.Labels(held),
		Data: data,
	}
	if _, err := secrets.Update(context.Background(), secret, metav1.UpdateOptions{}); err == nil {
		return
	}
	_, err = secrets.Create(context.Background(), secret, metav1.CreateOptions{})
	require.NoError(s.t, err)
}
