package bot_test

import (
	"crypto"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/bot"
)

// endpoint stands in for the controller's token endpoint, which htu names and the place has reached
// at server's address.
type endpoint struct {
	server *httptest.Server
	root   string

	mu     sync.Mutex
	status int
	answer map[string]any
	// forms are the forms of the requests proved with the nonce asked for, keys the thumbprints of
	// their proofs' keys, and requests counts every request.
	forms    []url.Values
	keys     []string
	requests int
}

func startEndpoint(t *testing.T) *endpoint {
	t.Helper()
	e := &endpoint{status: http.StatusOK, answer: map[string]any{
		"access_token": "service-token", "token_type": "Bearer", "expires_in": 900,
	}}
	e.server = httptest.NewTLSServer(e)
	t.Cleanup(e.server.Close)
	e.root = filepath.Join(t.TempDir(), "root.crt")
	writeFile(t, e.root, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: e.server.Certificate().Raw})))
	return e
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.requests++
	key, _, claims, ok := verify(r.Header.Get("DPoP"))
	if !ok || r.Method != http.MethodPost || r.URL.Path != "/oauth/token" || r.Header.Get("Authorization") != "" ||
		claims["htm"] != http.MethodPost || claims["htu"] != htu || claims["jti"] == "" || r.ParseForm() != nil || claims["ath"] != hashOf(r.PostForm.Get("subject_token")) {
		answer(w, http.StatusBadRequest, map[string]string{"error": "invalid_dpop_proof"})
		return
	}
	if claims["nonce"] != "nonce-2" {
		w.Header().Set("DPoP-Nonce", "nonce-2")
		answer(w, http.StatusBadRequest, map[string]string{"error": "use_dpop_nonce"})
		return
	}
	sum, _ := key.Thumbprint(crypto.SHA256)
	e.forms = append(e.forms, r.PostForm)
	e.keys = append(e.keys, base64.RawURLEncoding.EncodeToString(sum))
	answer(w, e.status, e.answer)
}

// hashOf is the ath of a proof presenting token (RFC 9449 §4.2).
func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// exchanging is a running source with its token, reaching e as the endpoint of origin.
func exchanging(t *testing.T, e *endpoint, origin string) (*bot.TokenSource, *connector) {
	t.Helper()
	c := newConnector(t)
	source, _ := running(t, c)
	source.ExchangeAt(e.server.URL, origin, e.root)
	require.Eventually(t, func() bool { return source.Token() != "" }, 5*time.Second, time.Millisecond)
	return source, c
}

func TestTokenSource_ExchangesItsTokenForAnUnboundTokenOfOneAudienceWithAProof(t *testing.T) {
	e := startEndpoint(t)
	source, c := exchanging(t, e, "https://garam.test")
	subject := source.Token()

	token, life, err := source.Exchange(t.Context(), "codehub")

	require.NoError(t, err)
	assert.Equal(t, "service-token", token)
	assert.Equal(t, 15*time.Minute, life)
	require.Len(t, e.forms, 1)
	assert.Equal(t, url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":        {subject},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:access_token"},
		"audience":             {"codehub"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:jwt"},
	}, e.forms[0])
	assert.Equal(t, c.bound[subject], e.keys[0], "the proof is not of the key the subject token is bound to")
}

func TestTokenSource_RefusesAnAnswerNoWorkspaceMayHold(t *testing.T) {
	for name, answered := range map[string]map[string]any{
		"a token bound to a key":     {"access_token": "secret-answer", "token_type": "DPoP", "expires_in": 900},
		"a token with no expiry":     {"access_token": "secret-answer", "token_type": "Bearer"},
		"a token of more than 3600s": {"access_token": "secret-answer", "token_type": "Bearer", "expires_in": 3601},
		"no token":                   {"token_type": "Bearer", "expires_in": 900},
	} {
		t.Run(name, func(t *testing.T) {
			e := startEndpoint(t)
			e.answer = answered
			source, _ := exchanging(t, e, "https://garam.test")

			token, _, err := source.Exchange(t.Context(), "codehub")

			require.Error(t, err)
			assert.Empty(t, token)
			assert.NotContains(t, err.Error(), "secret-answer")
		})
	}
}

func TestTokenSource_NamesTheEndpointsRefusalAndNothingOfTheRequest(t *testing.T) {
	e := startEndpoint(t)
	e.status, e.answer = http.StatusBadRequest, map[string]any{"error": "invalid_target"}
	source, _ := exchanging(t, e, "https://garam.test")

	_, _, err := source.Exchange(t.Context(), "codehub")

	require.EqualError(t, err, "the token endpoint refused the token: 400 invalid_target")
}

func TestTokenSource_SendsNothingToAnEndpointThePlaceDidNotConfigure(t *testing.T) {
	for name, origin := range map[string]string{
		"another host": "https://other.test", "another port": "https://garam.test:8443", "no origin": "",
	} {
		t.Run(name, func(t *testing.T) {
			e := startEndpoint(t)
			source, _ := exchanging(t, e, origin)

			_, _, err := source.Exchange(t.Context(), "codehub")

			require.ErrorIs(t, err, bot.ErrEndpointRefused)
			assert.Zero(t, e.requests)
		})
	}
	t.Run("a certificate the configured root does not verify", func(t *testing.T) {
		e := startEndpoint(t)
		writeFile(t, e.root, selfSignedRoot(t))
		source, _ := exchanging(t, e, "https://garam.test")

		_, _, err := source.Exchange(t.Context(), "codehub")

		require.ErrorContains(t, err, "certificate")
		assert.Zero(t, e.requests)
	})
}
