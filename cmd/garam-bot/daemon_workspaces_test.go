package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspacesOf_RefusesSomeOfTheContainerProvidersFlags(t *testing.T) {
	images := map[string]string{"claude-code": fixtureImage}
	for name, cfg := range map[string]daemonConfig{
		"the engine alone": {containerHost: "unix:///engine.sock"},
		"no engine":        {helperImage: fixtureImage, workspaceImages: images},
		"no image":         {containerHost: "unix:///engine.sock", helperImage: fixtureImage},
	} {
		_, _, err := workspacesOf(t.Context(), cfg, "place")
		assert.ErrorContains(t, err, "are set together", name)
	}
	_, _, err := workspacesOf(t.Context(), daemonConfig{workspaceNetwork: true}, "place")
	assert.ErrorContains(t, err, "--workspace-network needs", "a network with no workspaces")
	// The control: with none of them the daemon links no provider.
	provider, closeProvider, err := workspacesOf(t.Context(), daemonConfig{}, "place")
	require.NoError(t, err)
	assert.Nil(t, provider)
	assert.NoError(t, closeProvider())
}

func TestWorkspacesOf_TakesALoginFolderAtAPCWithAClaudeCodeImageAlone(t *testing.T) {
	cfg := daemonConfig{
		containerHost: "unix:///engine.sock", helperImage: fixtureImage,
		workspaceImages: map[string]string{"claude-code": fixtureImage}, userLoginDir: "/var/lib/login",
	}
	cfg.options.Logger = slog.New(slog.DiscardHandler)
	cfg.options.Kind = "naruHost"
	_, _, err := workspacesOf(t.Context(), cfg, "place")
	assert.ErrorContains(t, err, "pc's alone")

	cfg.options.Kind = "pc"
	other := cfg
	other.workspaceImages = map[string]string{"codex": fixtureImage}
	_, _, err = workspacesOf(t.Context(), other, "place")
	assert.ErrorContains(t, err, "needs --workspace-image claude-code=IMAGE")
	_, _, err = workspacesOf(t.Context(), daemonConfig{userLoginDir: "/var/lib/login", options: cfg.options}, "place")
	assert.ErrorContains(t, err, "--user-login-dir needs", "a login with no workspaces")

	// The control: at a PC with the image, the provider is linked.
	provider, closeProvider, err := workspacesOf(t.Context(), cfg, "place")
	require.NoError(t, err)
	assert.NotNil(t, provider)
	assert.NoError(t, closeProvider())
}

func TestWorkspacesOf_StopsAnOffPlacesHoldersOnceItsEngineAnswers(t *testing.T) {
	var lists atomic.Int32
	var stopped atomic.Bool
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.52")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			// The engine is not up at the first asking.
			if lists.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `[{"Id":"holder","Names":["/garam-place-ws.net"]}]`)
		case strings.HasSuffix(r.URL.Path, "/containers/holder/stop"):
			stopped.Store(true)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(engine.Close)
	cfg := daemonConfig{containerHost: "tcp://" + engine.Listener.Addr().String(), helperImage: fixtureImage, workspaceImages: map[string]string{"claude-code": fixtureImage}}
	cfg.options.Logger = slog.New(slog.DiscardHandler)

	_, closeProvider, err := workspacesOf(t.Context(), cfg, "place")
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeProvider() })

	assert.Eventually(t, stopped.Load, 10*time.Second, 10*time.Millisecond)
}

func TestWorkspacesOf_LinksAProviderWithNoNetworkBesideOneWhoseNetworkIsOn(t *testing.T) {
	cfg := daemonConfig{
		containerHost: "unix:///engine.sock", helperImage: fixtureImage,
		workspaceImages: map[string]string{"claude-code": fixtureImage},
	}
	cfg.options.Logger = slog.New(slog.DiscardHandler)
	off, closeOff, err := workspacesOf(t.Context(), cfg, "place")
	require.NoError(t, err)
	assert.Nil(t, off.Isolated, "a place with no network has the one provider")
	require.NoError(t, closeOff())

	cfg.workspaceNetwork = true
	on, closeOn, err := workspacesOf(t.Context(), cfg, "place")
	require.NoError(t, err)
	assert.NotNil(t, on.Isolated, "a Bot that declares no egress has its workspace from it")
	caps, err := on.Isolated.Capabilities(t.Context())
	require.NoError(t, err)
	assert.False(t, caps.PublicNetwork, "the provider beside the one whose network is on has no network")
	assert.NoError(t, closeOn())
}
