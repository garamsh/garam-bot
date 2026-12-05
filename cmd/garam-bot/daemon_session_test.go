//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// adapterStub is workspacefake whose dialed port answers as a claude-code adapter does up to an
// opened session, and keeps what it was asked.
type adapterStub struct {
	*workspacefake.Provider

	mu       sync.Mutex
	workload workspace.Name
	spec     agent.SessionSpec
	bearer   string
}

func (a *adapterStub) Dial(ctx context.Context, name workspace.Name, port uint16) (net.Conn, error) {
	// The fake's own Dial, for its refusals.
	echo, err := a.Provider.Dial(ctx, name, port)
	if err != nil {
		return nil, err
	}
	_ = echo.Close()
	caller, served := net.Pipe()
	listener := &oneConn{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
	listener.conn <- served
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent/v1alpha1/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(agent.Info{Harness: "claude-code", Version: "1", SpecRelease: "0.5.0"})
	})
	mux.HandleFunc("PUT /agent/v1alpha1/sessions/{session}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := json.NewDecoder(r.Body).Decode(&a.spec); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		a.workload, a.bearer = name, r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "{}")
	})
	go func() { _ = (&http.Server{Handler: mux, ReadHeaderTimeout: time.Second}).Serve(listener) }()
	return caller, nil
}

// oneConn is a listener of one connection.
type oneConn struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return &net.TCPAddr{} }

// sharedOutput is the child's output, written while the test may read it.
type sharedOutput struct {
	mu      sync.Mutex
	written bytes.Buffer
}

func (o *sharedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.written.Write(p)
}

func (o *sharedOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.written.String()
}

// TestDaemon_OpensADeclaredBotsSessionInItsWorkspace runs the daemon's host runner with this binary
// as its host child, over a stand-in for the container provider and the adapter in the workspace.
func TestDaemon_OpensADeclaredBotsSessionInItsWorkspace(t *testing.T) {
	t.Setenv(runAsBinaryEnv, "1")
	// The inbox's and status files' paths need no short directory; nothing here is a socket.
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
	for name, manifest := range map[string]string{
		"class.yaml": "apiVersion: bot.garam.sh/v1alpha1\nkind: WorkspaceClass\nmetadata: {name: standard}\n" +
			"spec: {provider: container, resources: {cpu: '1', memory: 1Gi, disk: 1Gi}}\n",
		"ada.yaml": "apiVersion: bot.garam.sh/v1alpha1\nkind: Bot\nmetadata: {name: ada, namespace: default}\n" +
			"spec:\n  persona: {role: Writer}\n  agent: {harness: claude-code}\n" +
			"  workspaces: [{name: main, template: {class: standard, lifetime: Bot}}]\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(options.DeclarationsDir, name), []byte(manifest), 0o600))
	}
	svc, err := daemon.NewService(options)
	require.NoError(t, err)
	stub := &adapterStub{Provider: workspacefake.New(workspace.Capabilities{Egress: true, Stdin: true, Labels: true})}
	var output sharedOutput
	runner, err := daemon.NewHostRunner(svc, daemon.HostRunnerOptions{
		Executable: os.Args[0], Dir: filepath.Join(dir, "host"), InboxDir: filepath.Join(dir, "inbox"),
		Output: &output, Logger: logger,
		Workspaces: &daemon.WorkspaceProvider{Name: "container", Provider: stub, Images: map[string]string{"claude-code": fixtureImage}},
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

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		assert.NotEmpty(c, stub.workload, "no session was opened")
	}, 30*time.Second, 50*time.Millisecond)

	stub.mu.Lock()
	defer stub.mu.Unlock()
	assert.Equal(t, "ada", stub.spec.Bot.Name)
	assert.Equal(t, agent.Model{UserLogin: true}, stub.spec.Model, "a PC's model credential is its user's login")
	token, found := strings.CutPrefix(stub.bearer, "Bearer ")
	require.True(t, found)
	written, err := stub.ReadFile(context.Background(), stub.workload, agent.TokenPath)
	require.NoError(t, err)
	assert.Equal(t, string(written), token, "the adapter's token is the one written into the workspace")
}
