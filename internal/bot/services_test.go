package bot_test

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/internal/bot"
)

const codehubTokenFile = "/run/garam-bot/services/codehub/token"

// exchanger stands in for the controller's token endpoint behind a Workspace.
type exchanger struct {
	life time.Duration
	err  error

	mu        sync.Mutex
	audiences []string
}

func (e *exchanger) Exchange(_ context.Context, audience string) (string, time.Duration, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.audiences = append(e.audiences, audience)
	if e.err != nil {
		return "", 0, e.err
	}
	return "service-token", e.life, nil
}

func (e *exchanger) asked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.audiences)
}

// driveServices runs a Workspace of a Bot naming codehub under audience, exchanging at identity.
func driveServices(t *testing.T, identity bot.ServiceExchanger, audience, credential string) (*bot.Workspace, *trustingConnector, *reported, *sleeps) {
	t.Helper()
	c := &trustingConnector{}
	server := httptest.NewTLSServer(c)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	trustFile, credentialFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "credential")
	require.NoError(t, os.WriteFile(trustFile,
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	require.NoError(t, os.WriteFile(credentialFile, []byte(credential), 0o600))
	key, err := bot.NewKey()
	require.NoError(t, err)
	waits, r := &sleeps{}, &reported{}
	w, err := bot.NewWorkspace(bot.WorkspaceConfig{
		URL: server.URL, TrustFile: trustFile, CredentialFile: credentialFile, Attachment: attachment, Key: key,
		Sleep: waits.sleep, Identity: identity,
		Services: []v1alpha1.ServicePermission{{Name: "codehub", Server: "https://codehub.place.test", Audience: audience}},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx, r.add)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return w, c, r, waits
}

// writes answers the writes that hold the session's tokens, and the services' token in each, empty
// where it holds none.
func writes(c *trustingConnector) []string {
	var found []string
	for _, files := range c.recorded() {
		if _, tokens := trustOf(files); !tokens {
			continue
		}
		content := ""
		for _, f := range files {
			if f.Path == codehubTokenFile {
				content = string(f.Content)
			}
		}
		found = append(found, content)
	}
	return found
}

func TestWorkspace_WritesAServicesTokenAndWritesItAgainWithinItsLife(t *testing.T) {
	for name, c := range map[string]struct{ life, wait time.Duration }{
		"a token of an hour":      {time.Hour, 40 * time.Minute},
		"a token of five minutes": {5 * time.Minute, 200 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			e := &exchanger{life: c.life}
			w, connector, _, waits := driveServices(t, e, "codehub", "credential")
			require.Eventually(t, func() bool { return slices.Contains(waits.recorded(), c.wait) },
				5*time.Second, time.Millisecond, "the next write is not %s on: %v", c.wait, waits.recorded())
			assert.Equal(t, []string{"service-token"}, writes(connector))
			assert.Equal(t, []string{"codehub"}, e.asked())
			assert.Len(t, w.Services(), 1)
		})
	}
}

func TestWorkspace_WritesNoFileAfterAFailedExchangeAndMakesItAgain(t *testing.T) {
	e := &exchanger{err: errors.New("the endpoint is down")}
	w, connector, r, _ := driveServices(t, e, "codehub", "credential")
	require.Eventually(t, func() bool { return len(writes(connector)) >= 2 }, 5*time.Second, time.Millisecond,
		"a failed exchange is not made again")
	assert.Equal(t, "", writes(connector)[0], "a failed exchange wrote a token file")
	assert.Contains(t, r.all()[0], `no token for the service "codehub": the endpoint is down`)
	assert.Equal(t, []bot.ServiceStatus{{Name: "codehub", Reason: bot.ServiceExchangeFailed}}, w.Status().Services)
}

func TestWorkspace_HoldsAServiceUnavailable(t *testing.T) {
	// A credential whose iss is the Kubernetes API server's audience; its signature is not read.
	const issued = "eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJodHRwczovL2t1YmVybmV0ZXMuZGVmYXVsdC5zdmMifQ.c2ln"
	for name, c := range map[string]struct {
		bound    bool
		audience string
		reason   string
		asked    int
	}{
		"under no controller binding":      {false, "codehub", bot.ServiceNoControllerBinding, 0},
		"of the model gateway's audience":  {true, "garam-model-gateway", bot.ServicePlaceAudience, 0},
		"of the tool proxy's audience":     {true, "garam-tool-proxy", bot.ServicePlaceAudience, 0},
		"of the connector's audience":      {true, "garam-connector", bot.ServicePlaceAudience, 0},
		"of the workspace's audience":      {true, "garam-workspace", bot.ServicePlaceAudience, 0},
		"of the API server's audience":     {true, "https://kubernetes.default.svc", bot.ServicePlaceAudience, 0},
		"at an endpoint the place refuses": {true, "codehub", bot.ServiceEndpointRefused, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := &exchanger{life: time.Hour, err: bot.ErrEndpointRefused}
			var identity bot.ServiceExchanger
			if c.bound {
				identity = e
			}
			w, connector, _, _ := driveServices(t, identity, c.audience, issued)
			require.Eventually(t, func() bool { return len(writes(connector)) > 0 }, 5*time.Second, time.Millisecond)
			assert.Equal(t, "", writes(connector)[0])
			assert.Empty(t, w.Services())
			assert.Equal(t, []bot.ServiceStatus{{Name: "codehub", Reason: c.reason}}, w.Status().Services)
			if c.asked == 0 {
				assert.Empty(t, e.asked(), "an exchange was made for a service held unavailable")
			}
		})
	}
}
