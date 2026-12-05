//go:build unix

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/bot-token/v1alpha1/reference"
	daemonapi "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
	"github.com/garamsh/garam-bot/internal/bot"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// placeConnector stands in for a controller's connector at the daemon's place, in front of interface
// 6's reference server: it verifies the place's credential as interface 12's CRED-2 and CRED-4 say, for
// the audience of its binding, and presents the reference's own for the same host instance in its place.
// The reference answers everything else.
type placeConnector struct {
	svc      daemon.Service
	dir      string
	audience string
	started  time.Time

	mu sync.Mutex
	// reference holds the reference's credential for each place credential, so a credential spent
	// stays spent.
	reference map[string]string
	refused   []string
}

func (c *placeConnector) fixture(args ...string) (reference.CredentialAnswer, error) {
	var out strings.Builder
	var answer reference.CredentialAnswer
	if status := reference.Main(context.Background(), append([]string{"--dir", c.dir}, args...), &out, io.Discard); status != 0 {
		return answer, assert.AnError
	}
	return answer, json.Unmarshal([]byte(out.String()), &answer)
}

// verify answers the host instance a credential of the place names.
func (c *placeConnector) verify(credential string) (string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	var claims jwt.Claims
	if err := token.Claims(c.svc.JWKS(), &claims); err != nil {
		return "", err
	}
	place := c.svc.Place()
	if err := claims.Validate(jwt.Expected{
		Issuer: daemonapi.IssuerPrefix + place.ID, Subject: place.Host.Instance, Time: time.Now(),
	}); err != nil {
		return "", err
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != c.audience {
		return "", assert.AnError
	}
	if claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > time.Hour || claims.IssuedAt.Time().Before(c.started) {
		return "", assert.AnError
	}
	return claims.Subject, nil
}

func (c *placeConnector) exchange(credential, named string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	instance, err := c.verify(credential)
	if err != nil {
		c.refused = append(c.refused, named)
		return "", false
	}
	if held, ok := c.reference[credential]; ok {
		return held, true
	}
	if _, err := c.fixture("host", instance, "default", "--bot", "ada", "--bot", "bob", "--bot", "eve"); err != nil {
		return "", false
	}
	issued, err := c.fixture("credential", "--host", instance)
	if err != nil {
		return "", false
	}
	c.reference[credential] = issued.Credential
	return issued.Credential, true
}

// startPlaceConnector serves the reference behind a placeConnector, and answers its base URL and trust.
func startPlaceConnector(t *testing.T, svc daemon.Service) (*placeConnector, string, string) {
	t.Helper()
	c := &placeConnector{svc: svc, dir: t.TempDir(), audience: "garam-connector",
		started: time.Now().Truncate(time.Second), reference: map[string]string{}}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		reference.Main(ctx, []string{"--dir", c.dir, "serve"}, io.Discard, io.Discard)
	}()
	t.Cleanup(func() { cancel(); <-served })
	var base []byte
	require.Eventually(t, func() bool {
		var err error
		base, err = os.ReadFile(filepath.Join(c.dir, reference.URLFile))
		return err == nil && len(base) > 0
	}, 10*time.Second, 10*time.Millisecond)
	target, err := url.Parse(strings.TrimSpace(string(base)))
	require.NoError(t, err)
	roots, err := os.ReadFile(filepath.Join(c.dir, reference.TrustFile))
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(roots))
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		issued, ok := c.exchange(credential, r.Header.Get("Garam-Bot"))
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_credential"}`)
			return
		}
		r.Header.Set("Authorization", "Bearer "+issued)
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	trust := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return c, server.URL, string(trust)
}

// TestDaemon_GivesABoundBotsPartItsControllersToken runs the daemon's host runner with this binary as
// its host child, and a controller's interface 6 server over the reference.
func TestDaemon_GivesABoundBotsPartItsControllersToken(t *testing.T) {
	t.Setenv(runAsBinaryEnv, "1")
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	options := daemon.Options{
		StateDir:        filepath.Join(dir, "state"),
		DeclarationsDir: filepath.Join(dir, "declarations"),
		BindingsDir:     filepath.Join(dir, "bindings"),
		Logger:          logger,
	}
	require.NoError(t, os.MkdirAll(options.DeclarationsDir, 0o700))
	require.NoError(t, os.MkdirAll(options.BindingsDir, 0o700))
	svc, err := daemon.NewService(options)
	require.NoError(t, err)
	connector, base, trust := startPlaceConnector(t, svc)
	// The reference holds ada and bob as garam's, and eve as the cluster's own.
	for name, owner := range map[string]string{"ada": "garam", "bob": "garam", "eve": "cluster"} {
		_, err := connector.fixture("bot", "default", name, "--owner", owner)
		require.NoError(t, err)
	}
	// Both bindings reach the one connector, which takes the credential of the binding garam alone.
	for _, name := range []string{"garam", "other"} {
		binding, err := json.Marshal(daemonapi.Binding{Name: name, BotTokenURL: base, Trust: trust})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(options.BindingsDir, name+".json"), binding, 0o600))
	}
	for name, owner := range map[string]string{"ada": "garam", "bob": "other", "carl": "", "eve": "garam"} {
		labels := ""
		if owner != "" {
			labels = ", labels: {bot.garam.sh/managed-by: " + owner + "}"
		}
		require.NoError(t, os.WriteFile(filepath.Join(options.DeclarationsDir, name+".yaml"), []byte(
			"apiVersion: bot.garam.sh/v1alpha1\nkind: Bot\nmetadata: {name: "+name+", namespace: default"+labels+"}\n"+
				"spec:\n  persona: {role: Writer}\n  agent: {harness: claude-code}\n"), 0o600))
	}
	var output sharedOutput
	hostDir := filepath.Join(dir, "host")
	runner, err := daemon.NewHostRunner(svc, daemon.HostRunnerOptions{
		Executable: os.Args[0], Dir: hostDir, InboxDir: filepath.Join(dir, "inbox"), Output: &output, Logger: logger,
		Workspaces: &daemon.WorkspaceProvider{Name: "container", Provider: workspacefake.New(workspace.Capabilities{}),
			Images: map[string]string{"claude-code": fixtureImage}},
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	for _, run := range []func(context.Context){svc.Run, runner.Run} {
		running.Add(1)
		go func() {
			defer running.Done()
			run(ctx)
		}()
	}
	t.Cleanup(func() {
		cancel()
		running.Wait()
		if t.Failed() {
			t.Log(output.String())
		}
	})

	status := func(name string) (bot.Status, bool) {
		var s bot.Status
		data, err := os.ReadFile(filepath.Join(hostDir, "bots", name, "status.json"))
		return s, err == nil && json.Unmarshal(data, &s) == nil
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		ada, ok := status("ada")
		if assert.True(c, ok) && assert.NotNil(c, ada.Token) {
			assert.False(c, ada.Token.ObtainedAt.IsZero(), "ada obtained no token")
			assert.False(c, ada.Token.Stale)
		}
		for _, name := range []string{"bob", "eve"} {
			s, ok := status(name)
			if assert.True(c, ok) && assert.NotNil(c, s.Token) {
				assert.True(c, s.Token.Stale, "%s was not refused", name)
			}
		}
		_, ok = status("carl")
		assert.True(c, ok)
	}, 60*time.Second, 100*time.Millisecond)

	for _, name := range []string{"bob", "eve"} {
		refused, ok := status(name)
		require.True(t, ok)
		assert.True(t, refused.Token.ObtainedAt.IsZero(), "%s holds a token", name)
		assert.Equal(t, bot.StateRunning, refused.State, "a Bot with no token runs on")
	}
	ada, _ := status("ada")
	eve, _ := status("eve")
	assert.Equal(t, ada.Availability.Reason, eve.Availability.Reason, "the token is no part of availability")
	carl, _ := status("carl")
	assert.Nil(t, carl.Token, "a Bot the place declared has no controller")
	connector.mu.Lock()
	defer connector.mu.Unlock()
	assert.Contains(t, connector.refused, "bob", "a credential of another binding's audience")
	assert.NotContains(t, connector.refused, "ada")
}
