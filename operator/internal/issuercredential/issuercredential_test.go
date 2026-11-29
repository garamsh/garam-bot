package issuercredential_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
)

const (
	apiIssuer = "https://kubernetes.default.svc"
	audience  = "garam-tool-proxy"
	namespace = "garam-system"
	account   = "garam-connector"
	pod       = "garam-connector-0"
	podUID    = "pod-uid"
)

type keys struct{ key *ecdsa.PrivateKey }

func (k keys) Keys(context.Context) (issuercredential.Issuer, error) {
	return issuercredential.Issuer{URL: apiIssuer, Keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &k.key.PublicKey, KeyID: "k1", Algorithm: string(jose.ES256), Use: "sig"},
	}}}, nil
}

// pods answers the connector's Pod alone.
type pods struct{}

func (pods) Pod(_ context.Context, ns, name string) (issuercredential.Pod, bool, error) {
	if ns != namespace || name != pod {
		return issuercredential.Pod{}, false, nil
	}
	return issuercredential.Pod{UID: podUID, ServiceAccount: account}, true, nil
}

func sign(t *testing.T, key *ecdsa.PrivateKey, audiences ...string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
	require.NoError(t, err)
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: apiIssuer, Subject: "system:serviceaccount:" + namespace + ":" + account, Audience: audiences,
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(10 * time.Minute)),
	}).Claims(map[string]any{"kubernetes.io": map[string]any{
		"namespace": namespace, "pod": map[string]any{"name": pod, "uid": podUID},
		"serviceaccount": map[string]any{"name": account},
	}}).Serialize()
	require.NoError(t, err)
	return raw
}

func TestVerifier_TakesACredentialOfItsOwnAudienceAloneAndChecksItsPod(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	v, err := issuercredential.New(issuercredential.Config{
		Keys: keys{key}, Pods: pods{}, Audience: audience, MaxLife: time.Hour, Leeway: time.Minute,
	})
	require.NoError(t, err)
	verified, err := v.Verify(context.Background(), sign(t, key, audience))
	require.NoError(t, err, "control: a credential of the service's own audience")
	assert.Equal(t, namespace+"/"+account, verified.Issuer)
	assert.NoError(t, v.CheckPod(context.Background(), verified), "control: its Pod is the issuer's, live")
	for name, raw := range map[string]string{
		"another service's audience":     sign(t, key, "garam-model-gateway"),
		"its own audience with another":  sign(t, key, audience, "garam-model-gateway"),
		"another service's with its own": sign(t, key, "garam-model-gateway", audience),
		"not a JWT":                      "not-a-jwt",
	} {
		_, err := v.Verify(context.Background(), raw)
		assert.ErrorIs(t, err, issuercredential.ErrCredential, name)
	}
	gone := verified
	gone.Pod.UID = "another-uid"
	assert.ErrorIs(t, v.CheckPod(context.Background(), gone), issuercredential.ErrCredential, "a Pod of another UID")
}

func TestNew_RefusesAVerifierWithoutItsKeysPodsAudienceOrLife(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	whole := issuercredential.Config{Keys: keys{key}, Pods: pods{}, Audience: audience, MaxLife: time.Hour}
	for name, change := range map[string]func(*issuercredential.Config){
		"no keys":     func(c *issuercredential.Config) { c.Keys = nil },
		"no Pods":     func(c *issuercredential.Config) { c.Pods = nil },
		"no audience": func(c *issuercredential.Config) { c.Audience = "" },
		"no life":     func(c *issuercredential.Config) { c.MaxLife = 0 },
	} {
		cfg := whole
		change(&cfg)
		_, err := issuercredential.New(cfg)
		assert.Error(t, err, name)
	}
	_, err = issuercredential.New(whole)
	assert.NoError(t, err, "control: the whole config")
}
