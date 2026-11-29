package daemon_test

import (
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// keyOf is the keys of svc's JWKS that kid names.
func keyOf(svc daemon.Service, kid string) []jose.JSONWebKey {
	set := svc.JWKS()
	return set.Key(kid)
}

// kidOf is the key a credential is signed with.
func kidOf(t *testing.T, credential string) string {
	t.Helper()
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256, jose.EdDSA, jose.RS256})
	require.NoError(t, err)
	require.Len(t, token.Headers, 1)
	return token.Headers[0].KeyID
}

func TestTheSigningKeyRotatesDaily(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	svc.SetHost(v1alpha1.HostRunning, "6f1c2b9e-1d2a-4c3b-9e8f-7a6b5c4d3e2f", "")
	first, err := svc.Credential("audience", 10*time.Minute)
	require.NoError(t, err)
	old := kidOf(t, first)
	require.Len(t, svc.JWKS().Keys, 1)

	f.clock.Add(24*time.Hour + time.Second)
	second, err := svc.Credential("audience", 10*time.Minute)
	require.NoError(t, err)
	assert.NotEqual(t, old, kidOf(t, second), "a day-old key is replaced (CRED-3)")
	assert.NotEmpty(t, keyOf(svc, old), "a replaced key is answered while a credential of it may live (CRED-3)")

	f.clock.Add(time.Hour + time.Second)
	assert.Empty(t, keyOf(svc, old), "a replaced key goes once no credential of it lives (CRED-3)")
	// Control: the key that replaced it is still answered.
	assert.NotEmpty(t, keyOf(svc, kidOf(t, second)))
}

func TestNoCredentialWithoutAHostChild(t *testing.T) {
	svc := newFixture(t).start(t)
	_, err := svc.Credential("audience", 10*time.Minute)
	assert.ErrorIs(t, err, daemon.ErrNoHost, "a credential names the host child's instance (CRED-1)")
	// Control: once a host child runs, one is issued.
	svc.SetHost(v1alpha1.HostRunning, "6f1c2b9e-1d2a-4c3b-9e8f-7a6b5c4d3e2f", "")
	_, err = svc.Credential("audience", 10*time.Minute)
	assert.NoError(t, err)
}
