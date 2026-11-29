package clusteridentity_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/cluster-connection/v1alpha1/reference"
	"github.com/garamsh/garam-bot/operator/internal/clusteridentity"
)

// refuseKeys has garam withdraw every key of the record, as iam:cluster.reissue does, and returns the
// record's GRN.
func refuseKeys(h *harness, connection clusteridentity.Connection) string {
	grn := string(connection.Cluster())
	h.fix("revoke-keys", reference.FixtureRequest{Cluster: reference.GRN(grn)})
	return grn
}

// mintFor writes a new registration token for the record grn to the token file.
func (h *harness) mintFor(grn string) {
	h.writeToken(h.fix("mint-token", reference.FixtureRequest{Cluster: reference.GRN(grn)})["registrationToken"].(string))
}

func pollFails(t *testing.T, client *http.Client, base string) bool {
	t.Helper()
	resp, err := client.Get(base + declPath + "?wait=0")
	if err != nil {
		return true
	}
	_ = resp.Body.Close()
	return resp.StatusCode != http.StatusOK
}

func TestReregister_RegistersAgainWithANewTokenAndANewKeyWhenTheKeyIsRefused(t *testing.T) {
	h := newHarness(t)
	connection := h.establish()
	registered := h.store.last().Registered
	grn := refuseKeys(h, connection)
	h.mintFor(grn)

	status := poll(t, connection.Client(), h.base)

	assert.Equal(t, http.StatusOK, status, "the new key authenticates")
	assert.Len(t, h.sent(regPath), 2)
	assert.Equal(t, clusteridentity.GRN(grn), connection.Cluster(), "the record is the same")
	stored := h.store.last()
	assert.Same(t, testKeys()[1], stored.Key, "a new key is generated")
	assert.Equal(t, grn, string(stored.Record.Cluster))
	assert.NotEqual(t, registered, stored.Registered, "the token that registered the key is the new one")
	assert.Empty(t, stored.Attempted)
	assert.Equal(t, kid(t, testKeys()[1]), h.exchangeKIDs()[len(h.exchangeKIDs())-1])
}

func TestReregister_ReregistersForATokenRequest(t *testing.T) {
	h := newHarness(t)
	connection := h.establish()
	grn := refuseKeys(h, connection)
	_, err := connection.Token(context.Background())
	require.Error(t, err, "setup: the key is refused")
	h.mintFor(grn)
	h.clock.advance(2 * time.Minute)

	token, err := connection.Token(context.Background())

	require.NoError(t, err)
	assert.NotEmpty(t, token)
	assert.Len(t, h.sent(regPath), 2)
}

func TestReregister_DoesNotPresentTheTokenThatRegisteredTheRecord(t *testing.T) {
	h := newHarness(t)
	connection := h.establish()
	refuseKeys(h, connection)

	failed := pollFails(t, connection.Client(), h.base)
	h.clock.advance(2 * time.Minute)
	stillFailed := pollFails(t, connection.Client(), h.base)

	assert.True(t, failed && stillFailed, "the refused key authenticates nothing")
	assert.Len(t, h.sent(regPath), 1, "the spent token is not presented again")
}

func TestReregister_DoesNotPresentTheTokenThatRegisteredTheRecordAfterARestart(t *testing.T) {
	h := newHarness(t)
	connection := h.establish()
	refuseKeys(h, connection)
	restarted, err := h.service().Establish(context.Background())
	require.NoError(t, err)

	failed := pollFails(t, restarted.Client(), h.base)

	assert.True(t, failed)
	assert.Len(t, h.sent(regPath), 1, "the stored digest of the registering token holds across the restart")
}

func TestReregister_DoesNotPresentANewTokenTwice(t *testing.T) {
	h := newHarness(t)
	connection := h.establish()
	grn := refuseKeys(h, connection)
	h.mintFor(grn)
	h.setIntercept(func(w http.ResponseWriter, r *http.Request, _ []byte, _ http.Handler) bool {
		if r.URL.Path == regPath {
			drop(t, w)
			return true
		}
		return false
	})
	require.True(t, pollFails(t, connection.Client(), h.base))
	restarted, err := h.service().Establish(context.Background())
	require.NoError(t, err)
	h.clock.advance(2 * time.Minute)

	require.True(t, pollFails(t, restarted.Client(), h.base))

	assert.Len(t, h.sent(regPath), 2, "a token whose answer was lost is not presented again, across a restart too")
}

func TestReregister_IsNotStartedByATransientExchangeFailure(t *testing.T) {
	for name, fail := range map[string]func(t *testing.T, w http.ResponseWriter){
		"a 5xx":     func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) },
		"no answer": func(t *testing.T, w http.ResponseWriter) { drop(t, w) },
		"a 429": func(_ *testing.T, w http.ResponseWriter) {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			connection := h.establish()
			h.mintFor(string(connection.Cluster()))
			h.setIntercept(func(w http.ResponseWriter, r *http.Request, _ []byte, _ http.Handler) bool {
				if r.URL.Path == tokenPath {
					fail(t, w)
					return true
				}
				return false
			})
			h.clock.advance(time.Hour)

			failed := pollFails(t, connection.Client(), h.base)

			assert.True(t, failed)
			assert.Len(t, h.sent(regPath), 1, "a new token was waiting, and was not presented")
		})
	}
}
