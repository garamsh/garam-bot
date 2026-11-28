package workspaceaccess_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
)

// toolless declares declared's Bot again with no tool.
func (h *harness) toolless(declared workspaceaccess.Declared) {
	declared.Tools = nil
	h.namespaces.mu.Lock()
	h.namespaces.bots[workspaceaccess.Bot{Namespace: watched, Name: mira}] = declared
	h.namespaces.mu.Unlock()
}

func (p *process) tokens() answered {
	return p.call(http.MethodPost, mainPath+access.TokensSuffix, nil)
}

func TestTokens_AnswersABotThatDeclaresToolsWaitingForGatewayWhereThePlaceHasNoToolIssuer(t *testing.T) {
	h := newHarness(t, options{noToolIssuer: true})
	declared := h.bot()
	p := h.instance(declared)
	p.running()

	refused := p.tokens()
	assert.Equal(t, http.StatusServiceUnavailable, refused.status, refused.raw)
	assert.Equal(t, access.CodeWaitingForGateway, refused.code)

	h.toolless(declared)
	answered := p.tokens()
	require.Equal(t, http.StatusOK, answered.status, "control: a Bot that declares no tool: %s", answered.raw)
	var tokens access.SessionTokens
	require.NoError(t, json.Unmarshal([]byte(answered.raw), &tokens))
	assert.NotEmpty(t, tokens.Model.Token)
	assert.Empty(t, tokens.Tools)
}

func TestTokens_AsksTheModelTokenForTheBotsUIDAndAnswersNoGatewayWhileItHasNone(t *testing.T) {
	h := newHarness(t, options{})
	declared := h.bot()
	p := h.instance(declared)
	p.running()
	h.issuer.mu.Lock()
	h.issuer.unavailable = true
	h.issuer.mu.Unlock()

	refused := p.tokens()
	assert.Equal(t, http.StatusServiceUnavailable, refused.status, refused.raw)
	assert.Equal(t, access.CodeWaitingForGateway, refused.code, "a model issuer that has no gateway now")

	h.issuer.mu.Lock()
	h.issuer.unavailable = false
	h.issuer.mu.Unlock()
	answered := p.tokens()
	require.Equal(t, http.StatusOK, answered.status, "control: once it has one: %s", answered.raw)
	var tokens access.SessionTokens
	require.NoError(t, json.Unmarshal([]byte(answered.raw), &tokens))
	assert.Len(t, tokens.Tools, 1, "a token for the one tool the Bot declares")
	h.issuer.mu.Lock()
	defer h.issuer.mu.Unlock()
	assert.Equal(t, []string{declared.UID}, h.issuer.asked, "the model token is asked for the Bot's UID")
}

func TestTokens_AnswersNoModelTokenItsIssuerAnsweredEmpty(t *testing.T) {
	h := newHarness(t, options{})
	declared := h.bot()
	h.toolless(declared)
	p := h.instance(declared)
	p.running()

	answered := p.tokens()
	require.Equal(t, http.StatusOK, answered.status, "control: an issuer that answers a token: %s", answered.raw)

	h.issuer.mu.Lock()
	h.issuer.empty = true
	h.issuer.mu.Unlock()
	refused := p.tokens()
	assert.NotEqual(t, http.StatusOK, refused.status, "an empty model token is answered: %s", refused.raw)
}

func TestTokens_TakesNothingOfTheBotsLimitWhileThePlaceHasNoGateway(t *testing.T) {
	for name, o := range map[string]options{"no model gateway now": {}, "no tool issuer": {noToolIssuer: true}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, o)
			declared := h.bot()
			p := h.instance(declared)
			p.running()
			h.issuer.mu.Lock()
			h.issuer.unavailable = !o.noToolIssuer
			h.issuer.mu.Unlock()

			// The Bot's burst is 20 calls; the instance's, 30, refused ones counted.
			for range 25 {
				refused := p.tokens()
				require.Equal(t, http.StatusServiceUnavailable, refused.status, refused.raw)
				require.Equal(t, access.CodeWaitingForGateway, refused.code, "a call refused before an issuer is asked")
			}
			h.issuer.mu.Lock()
			h.issuer.unavailable = false
			h.issuer.mu.Unlock()
			if o.noToolIssuer {
				h.toolless(declared)
			}
			answered := p.tokens()
			assert.Equal(t, http.StatusOK, answered.status, "the Bot's limit is whole once a gateway is: %s", answered.raw)
		})
	}
}

func TestTokens_AnswersAGatewaysRefusalForNowWithItsRetryAfter(t *testing.T) {
	h := newHarness(t, options{})
	declared := h.bot()
	h.toolless(declared)
	p := h.instance(declared)
	p.running()
	h.issuer.mu.Lock()
	h.issuer.refusal = workspaceaccess.RetryError{Err: errors.New("the model gateway answered 429"), Wait: 7 * time.Second}
	h.issuer.mu.Unlock()

	refused := p.tokens()
	assert.Equal(t, http.StatusServiceUnavailable, refused.status, refused.raw)
	assert.Equal(t, "7", refused.header.Get(access.HeaderRetryAfter))

	h.issuer.mu.Lock()
	h.issuer.refusal = errors.New("the model gateway answered 403")
	h.issuer.mu.Unlock()
	refused = p.tokens()
	assert.Equal(t, http.StatusServiceUnavailable, refused.status, refused.raw)
	assert.Empty(t, refused.header.Get(access.HeaderRetryAfter), "control: a refusal naming no wait")
}
