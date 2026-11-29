package toolproxy_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
	"github.com/garamsh/garam-bot/operator/internal/toolproxy"
)

// connectorUID is the connector's Pod's UID.
const (
	connectorUID = "uid-1"
)

// keys answers issuer, or err.
type keys struct {
	issuer issuercredential.Issuer
	err    error
}

func (k keys) Keys(context.Context) (issuercredential.Issuer, error) { return k.issuer, k.err }

func TestKeys_AnswersTheAPIServersKeysOrItsErrorAndRefusesADiscoveryOfNoIssuer(t *testing.T) {
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{KeyID: "api-server"}}}
	read, err := toolproxy.Keys{APIServer: keys{issuer: issuercredential.Issuer{URL: "https://kubernetes.default.svc", Keys: set}}}.Keys(context.Background())
	require.NoError(t, err)
	assert.Equal(t, set, read)
	read, err = toolproxy.Keys{APIServer: keys{issuer: issuercredential.Issuer{Keys: set}}}.Keys(context.Background())
	assert.Error(t, err, "a discovery answer that names no issuer")
	assert.Empty(t, read.Keys, "its keys are not answered")
	unreachable := errors.New("the API server is unreachable")
	_, err = toolproxy.Keys{APIServer: keys{err: unreachable}}.Keys(context.Background())
	assert.ErrorIs(t, err, unreachable)
}

// pods answers pod, live, or err, for the one Pod it holds.
type pods struct {
	namespace, name string
	pod             issuercredential.Pod
	live            bool
	err             error
}

func (p pods) Pod(_ context.Context, namespace, name string) (issuercredential.Pod, bool, error) {
	if namespace != p.namespace || name != p.name {
		return issuercredential.Pod{}, false, p.err
	}
	return p.pod, p.live, p.err
}

func TestPods_AnswersLiveAPodOfTheUIDAndServiceAccountAlone(t *testing.T) {
	connector := issuercredential.Pod{UID: connectorUID, ServiceAccount: "garam-connector"}
	held := pods{namespace: "garam-system", name: "garam-connector-0", pod: connector, live: true}
	for name, want := range map[string]struct {
		pods      pods
		uid       string
		live      bool
		unreadErr bool
	}{
		"control: the connector's live Pod": {pods: held, uid: connectorUID, live: true},
		"another UID":                       {pods: held, uid: "uid-2"},
		"another ServiceAccount": {pods: pods{namespace: held.namespace, name: held.name, live: true,
			pod: issuercredential.Pod{UID: connectorUID, ServiceAccount: "default"}}, uid: connectorUID},
		"a Pod ended or being deleted": {pods: pods{namespace: held.namespace, name: held.name, pod: connector}, uid: connectorUID},
		"an unread Pod":                {pods: pods{namespace: held.namespace, name: held.name, err: errors.New("unreachable")}, uid: connectorUID, unreadErr: true},
	} {
		live, err := toolproxy.Pods{Pods: want.pods, ServiceAccount: "garam-connector"}.PodLive(context.Background(), "garam-system", "garam-connector-0", want.uid)
		assert.Equal(t, want.unreadErr, err != nil, "%s: %v", name, err)
		assert.Equal(t, want.live, live, name)
	}
}

type serving struct {
	wait    time.Duration
	pending bool
}

func (s serving) Pending() (time.Duration, bool) { return s.wait, s.pending }

func TestWhileTrusted_AnswersEveryCall503WhileItsPairIsNotYetTrusted(t *testing.T) {
	served := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served++; w.WriteHeader(http.StatusOK) })
	pending := httptest.NewRecorder()
	toolproxy.WhileTrusted(serving{wait: 1500 * time.Millisecond, pending: true}, next).
		ServeHTTP(pending, httptest.NewRequest(http.MethodPost, "/tool-proxy/v1alpha1/tool-tokens", nil))
	assert.Equal(t, http.StatusServiceUnavailable, pending.Code)
	assert.Equal(t, "2", pending.Header().Get("Retry-After"), "Retry-After rounds up to whole seconds")
	var body interface8.ErrorBody
	require.NoError(t, json.Unmarshal(pending.Body.Bytes(), &body))
	assert.Equal(t, interface8.CodeTemporarilyUnavailable, body.Error)
	assert.Zero(t, served, "a call is passed on while the pair is not yet trusted")
	trusted := httptest.NewRecorder()
	toolproxy.WhileTrusted(serving{}, next).ServeHTTP(trusted, httptest.NewRequest(http.MethodPost, "/", nil))
	assert.Equal(t, http.StatusOK, trusted.Code, "control: a trusted pair passes the call on")
}
