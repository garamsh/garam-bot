package toolproxy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	toolproxyapi "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/toolproxy"
)

// signed is a credential of claims, signed by key under algorithm with kid.
func signed(t *testing.T, algorithm jose.SignatureAlgorithm, key any, kid string, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid))
	require.NoError(t, err)
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	require.NoError(t, err)
	return raw
}

// keySet is a place's keys: an ES256 key under kid "place", and an RS256 one under "rsa". Its Pods
// hold the connector's Pod live in another namespace too, and a Pod of no name or no UID live, so
// only the proxy's own checks refuse a Pod of a namespace not its issuer's, or of no name or UID.
type keySet struct {
	jwtIssuers
	rsa *rsa.PrivateKey
}

func (k *keySet) Keys(ctx context.Context) (jose.JSONWebKeySet, error) {
	set, err := k.jwtIssuers.Keys(ctx)
	set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.rsa.PublicKey, KeyID: "rsa", Algorithm: string(jose.RS256), Use: "sig"})
	return set, err
}

func (k *keySet) PodLive(ctx context.Context, namespace, name, uid string) (bool, error) {
	if name == "" || uid == "" {
		return true, nil
	}
	if namespace == "elsewhere" {
		return name == connectorPod && uid == connectorPodUID, nil
	}
	return k.jwtIssuers.PodLive(ctx, namespace, name, uid)
}

// issueWith answers the issue surface's answer to credential.
func issueWith(r *rig, credential string) *httptest.ResponseRecorder {
	return issueWithin(context.Background(), r, credential)
}

// issueWithin answers the issue surface's answer to credential, called within ctx.
func issueWithin(ctx context.Context, r *rig, credential string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(toolproxyapi.TokenRequest{Namespace: r.bot.Namespace, Name: r.bot.Name, UID: r.bot.UID, Tool: "github"})
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, toolproxyapi.TokensPath, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+credential)
	answer := httptest.NewRecorder()
	r.proxy.IssueSurface().ServeHTTP(answer, request)
	return answer
}

func TestProxy_VerifiesTheIssuersCredentialUnderISS1(t *testing.T) {
	now := time.Unix(1_900_000_000, 0)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keys := &keySet{jwtIssuers: jwtIssuers{key: newKey(t), now: func() time.Time { return now }}, rsa: rsaKey}
	r := newRig(t, &keys.jwtIssuers, func(c *toolproxy.Config) {
		c.Keys, c.Pods, c.Now = keys, keys, func() time.Time { return now }
	})
	leeway := toolproxyapi.CredentialLeeway
	// claims are a credential's that verifies, changed by change.
	claims := func(change func(map[string]any)) map[string]any {
		c := map[string]any{
			"sub": connector, "aud": []string{toolproxyapi.Audience},
			"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(),
			"kubernetes.io": map[string]any{"namespace": connectorNamespace, "pod": map[string]any{"name": connectorPod, "uid": connectorPodUID}},
		}
		if change != nil {
			change(c)
		}
		return c
	}
	es256 := func(change func(map[string]any)) string {
		return signed(t, jose.ES256, keys.key, "place", claims(change))
	}
	for name, want := range map[string]struct {
		credential string
		status     int
	}{
		"control: ES256":           {es256(nil), http.StatusOK},
		"RS256":                    {signed(t, jose.RS256, rsaKey, "rsa", claims(nil)), http.StatusOK},
		"HS256":                    {signed(t, jose.HS256, []byte("a shared secret of thirty-two bytes"), "place", claims(nil)), http.StatusUnauthorized},
		"PS256 of the RSA key":     {signed(t, jose.PS256, rsaKey, "rsa", claims(nil)), http.StatusUnauthorized},
		"a key the place lacks":    {signed(t, jose.ES256, newKey(t), "place", claims(nil)), http.StatusUnauthorized},
		"a kid the place lacks":    {signed(t, jose.ES256, keys.key, "elsewhere", claims(nil)), http.StatusUnauthorized},
		"two audiences":            {es256(func(c map[string]any) { c["aud"] = []string{toolproxyapi.Audience, "https://kubernetes.default.svc"} }), http.StatusUnauthorized},
		"another audience":         {es256(func(c map[string]any) { c["aud"] = []string{"https://kubernetes.default.svc"} }), http.StatusUnauthorized},
		"no audience":              {es256(func(c map[string]any) { delete(c, "aud") }), http.StatusUnauthorized},
		"no iat":                   {es256(func(c map[string]any) { delete(c, "iat") }), http.StatusUnauthorized},
		"no exp":                   {es256(func(c map[string]any) { delete(c, "exp") }), http.StatusUnauthorized},
		"an exp a second past":     {es256(func(c map[string]any) { c["exp"] = now.Add(-time.Second).Unix() }), http.StatusUnauthorized},
		"an exp now":               {es256(func(c map[string]any) { c["exp"] = now.Unix() }), http.StatusUnauthorized},
		"an iat within the leeway": {es256(func(c map[string]any) { c["iat"] = now.Add(leeway - time.Second).Unix() }), http.StatusOK},
		"an iat past the leeway":   {es256(func(c map[string]any) { c["iat"] = now.Add(leeway + time.Second).Unix() }), http.StatusUnauthorized},
		"an nbf within the leeway": {es256(func(c map[string]any) { c["nbf"] = now.Add(leeway - time.Second).Unix() }), http.StatusOK},
		"an nbf past the leeway":   {es256(func(c map[string]any) { c["nbf"] = now.Add(leeway + time.Second).Unix() }), http.StatusUnauthorized},
		"a life of an hour": {es256(func(c map[string]any) {
			c["iat"], c["exp"] = now.Add(-time.Minute).Unix(), now.Add(59*time.Minute).Unix()
		}), http.StatusOK},
		"a life of an hour and a second": {es256(func(c map[string]any) {
			c["iat"], c["exp"] = now.Add(-time.Minute).Unix(), now.Add(59*time.Minute+time.Second).Unix()
		}), http.StatusUnauthorized},
		"no sub": {es256(func(c map[string]any) { delete(c, "sub") }), http.StatusUnauthorized},
		"no Pod": {es256(func(c map[string]any) { delete(c, "kubernetes.io") }), http.StatusUnauthorized},
		"a Pod of another namespace": {es256(func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"namespace": "elsewhere", "pod": map[string]any{"name": connectorPod, "uid": connectorPodUID}}
		}), http.StatusUnauthorized},
		"a Pod of no name": {es256(func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"namespace": connectorNamespace, "pod": map[string]any{"name": "", "uid": connectorPodUID}}
		}), http.StatusUnauthorized},
		"a Pod of no UID": {es256(func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"namespace": connectorNamespace, "pod": map[string]any{"name": connectorPod, "uid": ""}}
		}), http.StatusUnauthorized},
		"a Pod of another UID": {es256(func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"namespace": connectorNamespace, "pod": map[string]any{"name": connectorPod, "uid": "another"}}
		}), http.StatusUnauthorized},
		"another issuer": {es256(func(c map[string]any) { c["sub"] = "system:serviceaccount:elsewhere:connector" }), http.StatusForbidden},
		"too long":       {es256(func(c map[string]any) { c["pad"] = strings.Repeat("a", 16<<10) }), http.StatusUnauthorized},
	} {
		answer := issueWith(r, want.credential)
		assert.Equal(t, want.status, answer.Code, "%s: %s", name, answer.Body.String())
	}
}

func TestProxy_ReadsThePlacesKeysOnceAWhileAndAgainForAKeyItLacks(t *testing.T) {
	at := &clock{now: time.Unix(1_900_000_000, 0)}
	issuers := &jwtIssuers{key: newKey(t), now: at.Now}
	r := newRig(t, issuers, func(c *toolproxy.Config) { c.Now = at.Now })
	credential := func(kid string) string {
		return signed(t, jose.ES256, issuers.key, kid, map[string]any{
			"sub": connector, "aud": []string{toolproxyapi.Audience},
			"iat": at.Now().Unix(), "exp": at.Now().Add(10 * time.Minute).Unix(),
			"kubernetes.io": map[string]any{"namespace": connectorNamespace, "pod": map[string]any{"name": connectorPod, "uid": connectorPodUID}},
		})
	}
	reads := func() int {
		issuers.mu.Lock()
		defer issuers.mu.Unlock()
		return issuers.keyReads
	}
	require.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code)
	require.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code)
	assert.Equal(t, 1, reads(), "the keys were read for each credential")
	assert.Equal(t, http.StatusUnauthorized, issueWith(r, credential("rotated")).Code)
	assert.Equal(t, 1, reads(), "a key the place lacks read the keys again within ten seconds")
	at.advance(11 * time.Second)
	assert.Equal(t, http.StatusUnauthorized, issueWith(r, credential("rotated")).Code)
	assert.Equal(t, 2, reads(), "a key the place lacks did not read the keys again after ten seconds")
	at.advance(4 * time.Minute)
	require.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code)
	assert.Equal(t, 2, reads(), "the keys were read again within five minutes")
	at.advance(time.Minute)
	require.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code)
	assert.Equal(t, 3, reads(), "the keys were not read again after five minutes")

	issuers.mu.Lock()
	issuers.keysUnread = true
	issuers.mu.Unlock()
	at.advance(5 * time.Minute)
	assert.Equal(t, http.StatusServiceUnavailable, issueWith(r, credential("place")).Code)
	assert.Equal(t, http.StatusServiceUnavailable, issueWith(r, credential("place")).Code)
	assert.Equal(t, 4, reads(), "a failed read was retried within ten seconds")
	issuers.mu.Lock()
	issuers.keysUnread = false
	issuers.mu.Unlock()
	at.advance(11 * time.Second)
	assert.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code, "the keys were not read again after a failed read")
	assert.Equal(t, 5, reads())

	// A read for a key the place lacks fails, and a key held and fresh is still used.
	issuers.mu.Lock()
	issuers.keysUnread = true
	issuers.mu.Unlock()
	at.advance(11 * time.Second)
	assert.Equal(t, http.StatusServiceUnavailable, issueWith(r, credential("rotated")).Code)
	assert.Equal(t, 6, reads())
	assert.Equal(t, http.StatusOK, issueWith(r, credential("place")).Code, "a key held and fresh was refused after a failed read")
	assert.Equal(t, 6, reads())
}

func TestProxy_FinishesAReadSharedWithACallerThatHungUp(t *testing.T) {
	for name, hold := range map[string]func(*jwtIssuers){
		"the keys": func(j *jwtIssuers) { j.holdKeys = true },
		"a Pod":    func(j *jwtIssuers) { j.holdPods = true },
	} {
		issuers := &jwtIssuers{key: newKey(t), now: time.Now, hold: make(chan struct{}), entered: make(chan struct{}, 1)}
		hold(issuers)
		r := newRig(t, issuers, nil)
		credential, err := issuers.issue(connector, "", time.Now(), 0)
		require.NoError(t, err)
		ctx, hangUp := context.WithCancel(context.Background())
		first, second := make(chan int, 1), make(chan int, 1)
		go func() { first <- issueWithin(ctx, r, credential).Code }()
		<-issuers.entered
		go func() { second <- issueWith(r, credential).Code }()
		// The second caller joins the read, and then the first hangs up while it is held.
		time.Sleep(100 * time.Millisecond)
		hangUp()
		time.Sleep(100 * time.Millisecond)
		close(issuers.hold)
		assert.Equal(t, http.StatusOK, <-second, "%s: the read the second caller shared ended with the first", name)
		assert.Equal(t, http.StatusOK, <-first, "%s: the read ended with the caller that began it", name)
	}
}

func TestProxy_ReadsAPodOnceInTenSeconds(t *testing.T) {
	at := &clock{now: time.Now()}
	issuers := &jwtIssuers{key: newKey(t), now: at.Now}
	r := newRig(t, issuers, func(c *toolproxy.Config) { c.Now = at.Now })
	reads := func() int {
		issuers.mu.Lock()
		defer issuers.mu.Unlock()
		return issuers.podReads
	}
	require.Equal(t, http.StatusOK, r.issue("github", "").Code)
	require.Equal(t, http.StatusOK, r.issue("github", "").Code)
	assert.Equal(t, 1, reads())
	issuers.mu.Lock()
	issuers.gone = true
	issuers.mu.Unlock()
	at.advance(11 * time.Second)
	assert.Equal(t, http.StatusUnauthorized, r.issue("github", "").Code, "a Pod gone was taken after ten seconds")
	assert.Equal(t, 2, reads())
}

func TestProxy_TakesACredentialBoundToNoPodWhereThePlaceSwitchesTheBindingOff(t *testing.T) {
	issuers := &jwtIssuers{key: newKey(t), now: time.Now}
	unbound := signed(t, jose.ES256, issuers.key, "place", map[string]any{
		"sub": connector, "aud": []string{toolproxyapi.Audience},
		"iat": time.Now().Unix(), "exp": time.Now().Add(10 * time.Minute).Unix(),
	})
	off := newRig(t, issuers, func(c *toolproxy.Config) { c.Pods, c.PodBindingOff = nil, true })
	answer := issueWith(off, unbound)
	assert.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	assert.Zero(t, issuers.podReads, "a Pod was read with the binding off")
	on := newRig(t, issuers, nil)
	assert.Equal(t, http.StatusUnauthorized, issueWith(on, unbound).Code, "control: the binding on refuses a credential bound to no Pod")
}
