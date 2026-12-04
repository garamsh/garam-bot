package reference_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/cluster-connection/v1alpha1/reference"
)

// botCall is one bot-token exchange, as the connector sends it.
type botCall struct {
	form   url.Values
	claims map[string]any
}

// botExchange is a record with one Bot declared on it, and the key a bot's process signs proofs by.
type botExchange struct {
	h       *harness
	key     *ecdsa.PrivateKey
	grn     reference.GRN
	actor   string
	id      string
	subject string
}

func newBotExchange(t *testing.T) botExchange {
	h := newHarness(t)
	grn, actor := h.connected()
	id := h.declare(grn, "", bot("mira"))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return botExchange{h: h, key: key, grn: grn, actor: actor, id: id, subject: "grn:reference/iam/bot/" + id}
}

// call is a good exchange carrying nonce.
func (b botExchange) call(nonce string) botCall {
	return botCall{
		form: url.Values{
			"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
			"subject_token":      {b.subject},
			"subject_token_type": {"urn:garam:params:oauth:token-type:bot"},
			"actor_token":        {b.actor},
			"actor_token_type":   {"urn:ietf:params:oauth:token-type:access_token"},
		},
		claims: map[string]any{
			"htm": "POST", "htu": b.h.base + "/oauth/token", "iat": b.h.clock.Now().Unix(), "jti": freshJTI(),
			"nonce": nonce,
		},
	}
}

// send makes the exchange, answering it and the nonce it carries.
func (b botExchange) send(c botCall) (answer, string) {
	t := b.h.t
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: b.key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	require.NoError(t, err)
	payload, err := json.Marshal(c.claims)
	require.NoError(t, err)
	signature, err := signer.Sign(payload)
	require.NoError(t, err)
	proof, err := signature.CompactSerialize()
	require.NoError(t, err)
	request, err := http.NewRequest(http.MethodPost, b.h.base+"/oauth/token", strings.NewReader(c.form.Encode()))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("DPoP", proof)
	response, err := b.h.http.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return answer{status: response.StatusCode, header: response.Header, body: read},
		response.Header.Get("DPoP-Nonce")
}

// nonce is the nonce the server answers a proof that carries none.
func (b botExchange) nonce() string {
	t := b.h.t
	t.Helper()
	c := b.call("")
	delete(c.claims, "nonce")
	got, nonce := b.send(c)
	require.Equal(t, http.StatusBadRequest, got.status, string(got.body))
	require.Equal(t, "use_dpop_nonce", got.json(t)["error"])
	require.NotEmpty(t, nonce)
	return nonce
}

func TestBotToken_AnswersADPoPTokenForABotPlacedOnTheRecord(t *testing.T) {
	b := newBotExchange(t)

	got, nonce := b.send(b.call(b.nonce()))

	require.Equal(t, http.StatusOK, got.status, string(got.body))
	assert.NotEmpty(t, nonce)
	body := got.json(t)
	assert.Equal(t, "DPoP", body["token_type"])
	assert.NotEmpty(t, body["access_token"])
	assert.EqualValues(t, 3600, body["expires_in"])
	assert.Equal(t, "urn:ietf:params:oauth:token-type:access_token", body["issued_token_type"])
}

func TestBotToken_RefusesWhatDoesNotHold(t *testing.T) {
	cases := map[string]struct {
		change func(b botExchange, c botCall)
		code   string
	}{
		"AUTH-5: a bot of no declaration": {
			func(_ botExchange, c botCall) { c.form.Set("subject_token", "grn:reference/iam/bot/none") },
			"invalid_request",
		},
		"AUTH-5: a bot of another organization": {
			func(b botExchange, c botCall) { c.form.Set("subject_token", "grn:other/iam/bot/"+b.id) },
			"invalid_request",
		},
		"AUTH-5: a bot placed on another record": {
			func(b botExchange, c botCall) {
				other := b.h.register(testKeys()[1])
				c.form.Set("subject_token", "grn:reference/iam/bot/"+b.h.declare(other, "", bot("nils")))
			},
			"invalid_request",
		},
		"AUTH-5: a deleted bot": {
			func(b botExchange, _ botCall) { b.h.fix("tombstone", reference.FixtureRequest{ID: b.id}) },
			"invalid_request",
		},
		"another subject_token_type": {
			func(_ botExchange, c botCall) {
				c.form.Set("subject_token_type", "urn:ietf:params:oauth:token-type:jwt")
			},
			"invalid_request",
		},
		"a client_id": {
			func(b botExchange, c botCall) { c.form.Set("client_id", string(b.grn)) },
			"invalid_request",
		},
		"a proof for another URL": {
			func(b botExchange, c botCall) { c.claims["htu"] = b.h.base + "/other" },
			"invalid_dpop_proof",
		},
		"a proof outside the window": {
			func(b botExchange, c botCall) { c.claims["iat"] = b.h.clock.Now().Unix() - 120 },
			"invalid_dpop_proof",
		},
		"a nonce never issued": {
			func(_ botExchange, c botCall) { c.claims["nonce"] = "never" },
			"use_dpop_nonce",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			b := newBotExchange(t)
			nonce := b.nonce()
			control, _ := b.send(b.call(nonce))
			require.Equal(t, http.StatusOK, control.status, "control: %s", control.body)
			c := b.call(nonce)
			tc.change(b, c)

			got, _ := b.send(c)

			assert.Equal(t, http.StatusBadRequest, got.status, string(got.body))
			assert.Equal(t, tc.code, got.json(t)["error"])
		})
	}
}

func TestBotToken_AnswersARefusedActorToken401AndLeavesTheProofUnspent(t *testing.T) {
	b := newBotExchange(t)
	c := b.call(b.nonce())
	c.form.Set("actor_token", "not-a-token")

	got, _ := b.send(c)

	require.Equal(t, http.StatusUnauthorized, got.status, string(got.body))
	assert.Equal(t, "invalid_token", got.json(t)["error"])
	assert.Equal(t, `DPoP error="invalid_token"`, got.header.Get("WWW-Authenticate"))
	c.form.Set("actor_token", b.actor)
	again, _ := b.send(c)
	assert.Equal(t, http.StatusOK, again.status, string(again.body))
}

func TestBotToken_RefusesAProofSpentBefore(t *testing.T) {
	b := newBotExchange(t)
	c := b.call(b.nonce())
	first, _ := b.send(c)
	require.Equal(t, http.StatusOK, first.status, "control: %s", first.body)

	again, _ := b.send(c)

	assert.Equal(t, http.StatusBadRequest, again.status)
	assert.Equal(t, "invalid_dpop_proof", again.json(t)["error"])
}
