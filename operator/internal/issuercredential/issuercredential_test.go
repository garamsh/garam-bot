package issuercredential_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"sync/atomic"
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
	now := time.Now()
	return signed(t, key, jwt.Claims{
		Audience: audiences, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now),
		Expiry: jwt.NewNumericDate(now.Add(10 * time.Minute)),
	})
}

// signed is a credential of the connector's ServiceAccount and Pod, of claims' audience and times,
// signed with the API server's key k1.
func signed(t *testing.T, key *ecdsa.PrivateKey, claims jwt.Claims) string {
	t.Helper()
	return signedWith(t, key, "k1", claims)
}

// signedWith is signed's credential, signed with the key kid names.
func signedWith(t *testing.T, key *ecdsa.PrivateKey, kid string, claims jwt.Claims) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid))
	require.NoError(t, err)
	claims.Issuer, claims.Subject = apiIssuer, "system:serviceaccount:"+namespace+":"+account
	raw, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{"kubernetes.io": map[string]any{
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

// signAt is a credential of the service's own audience, issued at iat and valid from nbf to exp.
func signAt(t *testing.T, key *ecdsa.PrivateKey, iat, nbf, exp time.Time) string {
	t.Helper()
	return signed(t, key, jwt.Claims{
		Audience: jwt.Audience{audience}, IssuedAt: jwt.NewNumericDate(iat), NotBefore: jwt.NewNumericDate(nbf),
		Expiry: jwt.NewNumericDate(exp),
	})
}

func TestVerifier_ReadsIatAndNbfWithItsLeewayAndRefusesALifePastItsMaximum(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Unix(1_900_000_000, 0)
	v, err := issuercredential.New(issuercredential.Config{
		Keys: keys{key}, Pods: pods{}, Audience: audience, MaxLife: time.Hour, Leeway: time.Minute,
		Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	exp := now.Add(30 * time.Minute)
	for name, want := range map[string]struct {
		iat, nbf, exp time.Time
		taken         bool
	}{
		"control: issued a minute ago":       {now.Add(-time.Minute), now.Add(-time.Minute), exp, true},
		"an iat within the leeway":           {now.Add(50 * time.Second), now, exp, true},
		"an iat past the leeway":             {now.Add(70 * time.Second), now, exp, false},
		"an nbf within the leeway":           {now, now.Add(50 * time.Second), exp, true},
		"an nbf past the leeway":             {now, now.Add(70 * time.Second), exp, false},
		"a life of the maximum":              {now.Add(-time.Minute), now.Add(-time.Minute), now.Add(59 * time.Minute), true},
		"a life of the maximum and a second": {now.Add(-time.Minute), now.Add(-time.Minute), now.Add(59*time.Minute + time.Second), false},
	} {
		_, err := v.Verify(context.Background(), signAt(t, key, want.iat, want.nbf, want.exp))
		if want.taken {
			assert.NoError(t, err, name)
		} else {
			assert.ErrorIs(t, err, issuercredential.ErrCredential, name)
		}
	}
}

// failingKeys answers keys' issuer until failing is set, and an error after.
type failingKeys struct {
	keys
	failing *atomic.Bool
}

func (k failingKeys) Keys(ctx context.Context) (issuercredential.Issuer, error) {
	if k.failing.Load() {
		return issuercredential.Issuer{}, errors.New("the API server is unreachable")
	}
	return k.keys.Keys(ctx)
}

func TestVerifier_UsesAKeyHeldAndFreshThoughALaterReadFailed(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	start := time.Now()
	now := start
	failing := &atomic.Bool{}
	v, err := issuercredential.New(issuercredential.Config{
		Keys: failingKeys{keys{key}, failing}, Pods: pods{}, Audience: audience, MaxLife: time.Hour,
		Leeway: time.Minute, Now: func() time.Time { return now },
	})
	require.NoError(t, err)
	claims := jwt.Claims{
		Audience: jwt.Audience{audience}, IssuedAt: jwt.NewNumericDate(start), NotBefore: jwt.NewNumericDate(start),
		Expiry: jwt.NewNumericDate(start.Add(30 * time.Minute)),
	}
	held, unheld := signed(t, key, claims), signedWith(t, key, "k2", claims)
	_, err = v.Verify(context.Background(), held)
	require.NoError(t, err, "the keys are read")

	failing.Store(true)
	now = start.Add(issuercredential.KeysRetry + time.Second)
	_, err = v.Verify(context.Background(), unheld)
	require.ErrorIs(t, err, issuercredential.ErrUnread, "a key not held is read for, and the read fails")
	_, err = v.Verify(context.Background(), held)
	assert.NoError(t, err, "a key held and fresh checks its credential though the read failed")

	now = start.Add(6 * time.Minute)
	_, err = v.Verify(context.Background(), unheld)
	require.ErrorIs(t, err, issuercredential.ErrUnread, "the read fails again")
	_, err = v.Verify(context.Background(), held)
	assert.ErrorIs(t, err, issuercredential.ErrUnread, "control: a key held but no longer fresh waits for a read")
}
