package workspacewire_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacewire"
)

// serve serves register on a socket and returns a connection to it.
func serve(t *testing.T, register func(*grpc.Server)) *grpc.ClientConn {
	t.Helper()
	endpoint := socket(t)
	listener, err := workspacewire.Listen(endpoint)
	require.NoError(t, err)
	server := grpc.NewServer()
	register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := workspacewire.Connect(endpoint)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })

	return conn
}

func serveProvider(t *testing.T, p v1alpha1.Provider) *grpc.ClientConn {
	t.Helper()

	return serve(t, func(s *grpc.Server) { workspacewire.Register(s, p, workspacewire.Info{Name: "test"}) })
}

// scripted answers what a test sets, and records what reached it.
type scripted struct {
	v1alpha1.Provider // nil: a test calls only what it sets

	err       error
	workspace v1alpha1.Workspace
	created   v1alpha1.Spec
	grace     time.Duration
	exec      v1alpha1.ExecRequest
	result    v1alpha1.ExecResult
	written   chan []byte
	dial      func(context.Context) (net.Conn, error)
}

func (s *scripted) Get(context.Context, v1alpha1.Name) (v1alpha1.Workspace, error) {
	return s.workspace, s.err
}

func (s *scripted) Create(_ context.Context, _ v1alpha1.Name, spec v1alpha1.Spec) (v1alpha1.Workspace, bool, error) {
	s.created = spec

	return s.workspace, true, s.err
}

func (s *scripted) Stop(_ context.Context, _ v1alpha1.Name, grace time.Duration) (v1alpha1.Workspace, error) {
	s.grace = grace

	return s.workspace, s.err
}

func (s *scripted) Exec(_ context.Context, _ v1alpha1.Name, req v1alpha1.ExecRequest) (v1alpha1.ExecResult, error) {
	s.exec = req

	return s.result, s.err
}

func (s *scripted) WriteFile(_ context.Context, _ v1alpha1.Name, _ string, content []byte) error {
	s.written <- content

	return s.err
}

func (s *scripted) Dial(ctx context.Context, _ v1alpha1.Name, _ uint16) (net.Conn, error) {
	return s.dial(ctx)
}

var sentinels = []error{
	v1alpha1.ErrInvalid, v1alpha1.ErrNotFound, v1alpha1.ErrSnapshotNotFound, v1alpha1.ErrConflict,
	v1alpha1.ErrDeleting, v1alpha1.ErrNotRunning, v1alpha1.ErrFileNotFound, v1alpha1.ErrUnsupported,
}

// matched returns the sentinels err matches.
func matched(err error) []error {
	var out []error
	for _, s := range sentinels {
		if errors.Is(err, s) {
			out = append(out, s)
		}
	}

	return out
}

// errorInfo returns the ErrorInfo of err's status, nil where it has none.
func errorInfo(err error) *errdetails.ErrorInfo {
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info
		}
	}

	return nil
}

func TestRefusals_WIRE7(t *testing.T) {
	for _, tc := range []struct {
		sentinel error
		reason   string
		code     codes.Code
	}{
		{v1alpha1.ErrInvalid, "invalid", codes.InvalidArgument},
		{v1alpha1.ErrNotFound, "not-found", codes.NotFound},
		{v1alpha1.ErrSnapshotNotFound, "snapshot-not-found", codes.NotFound},
		{v1alpha1.ErrConflict, "conflict", codes.AlreadyExists},
		{v1alpha1.ErrDeleting, "deleting", codes.FailedPrecondition},
		{v1alpha1.ErrNotRunning, "not-running", codes.FailedPrecondition},
		{v1alpha1.ErrFileNotFound, "file-not-found", codes.NotFound},
		{v1alpha1.ErrUnsupported, "unsupported", codes.Unimplemented},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			conn := serveProvider(t, &scripted{err: fmt.Errorf("%w: why", tc.sentinel)})

			// What a client of another language reads.
			_, raw := workspacewire.NewProviderClient(conn).Get(t.Context(), &workspacewire.GetRequest{Name: "w"})
			assert.Equal(t, tc.code, status.Code(raw))
			info := errorInfo(raw)
			require.NotNil(t, info)
			assert.Equal(t, "workspace.garam.sh", info.GetDomain())
			assert.Equal(t, tc.reason, info.GetReason())

			_, err := workspacewire.NewClient(conn).Get(t.Context(), "w")
			assert.Equal(t, []error{tc.sentinel}, matched(err))
			assert.ErrorContains(t, err, "why")
		})
	}
}

// bare answers Get with a status as given.
type bare struct {
	workspacewire.UnimplementedProviderServer
	err error
}

func (b bare) Get(context.Context, *workspacewire.GetRequest) (*workspacewire.GetResponse, error) {
	return nil, b.err
}

func TestRefusals_AStatusWithNoKnownReasonMatchesNoSentinel_WIRE7(t *testing.T) {
	withInfo := func(domain, reason string) error {
		s, err := status.New(codes.NotFound, "x").WithDetails(&errdetails.ErrorInfo{Domain: domain, Reason: reason})
		require.NoError(t, err)

		return s.Err()
	}
	get := func(answer error) error {
		conn := serve(t, func(s *grpc.Server) { workspacewire.RegisterProviderServer(s, bare{err: answer}) })
		_, err := workspacewire.NewClient(conn).Get(t.Context(), "w")

		return err
	}
	// Control: the same status under the domain and a known reason is read.
	require.ErrorIs(t, get(withInfo("workspace.garam.sh", "not-found")), v1alpha1.ErrNotFound)

	for name, answer := range map[string]error{
		"a code alone":      status.Error(codes.NotFound, "x"),
		"another domain":    withInfo("example.com", "not-found"),
		"an unknown reason": withInfo("workspace.garam.sh", "later-reason"),
		"an unserved rpc":   status.Error(codes.Unimplemented, "x"),
	} {
		t.Run(name, func(t *testing.T) {
			err := get(answer)
			require.Error(t, err)
			assert.Empty(t, matched(err))
		})
	}

	t.Run("another failure of the provider", func(t *testing.T) {
		_, err := workspacewire.NewClient(serveProvider(t, &scripted{err: errors.New("backend broke")})).Get(t.Context(), "w")
		assert.ErrorContains(t, err, "backend broke")
		assert.Empty(t, matched(err))
	})
}

func TestValues_WIRE4(t *testing.T) {
	spec := v1alpha1.Spec{
		Image:     referenceImage,
		Resources: v1alpha1.Resources{CPU: 2, MemoryBytes: 3, DiskBytes: 4},
		Env:       map[string]string{"A": "b"},
		Ports:     []uint16{7, 65535},
		Egress: []v1alpha1.EgressRule{{
			Prefix: netip.MustParsePrefix("2001:db8::/32"), Protocol: "later-protocol",
			Ports: []v1alpha1.PortRange{{First: 1, Last: 65535}},
		}},
		FromSnapshot: "Not_A_Name",
		Labels:       map[string]string{"example.com/owner": "me"},
	}
	provider := &scripted{workspace: v1alpha1.Workspace{
		Name: "w", Spec: spec, Status: v1alpha1.Status{Phase: "later-phase", Reason: "because"},
	}}
	client := workspacewire.NewClient(serveProvider(t, provider))

	ws, created, err := client.Create(t.Context(), "w", spec)
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, spec, provider.created)
	assert.Equal(t, provider.workspace, ws)

	_, err = client.Stop(t.Context(), "w", 90*time.Second+time.Nanosecond)
	require.NoError(t, err)
	assert.Equal(t, 90*time.Second+time.Nanosecond, provider.grace)
}

func TestValues_WhatTheGoTypeCannotHoldIsInvalid_WIRE4(t *testing.T) {
	conn := serveProvider(t, &scripted{})
	rpc := workspacewire.NewProviderClient(conn)
	create := func(spec *workspacewire.Spec) error {
		_, err := rpc.Create(t.Context(), &workspacewire.CreateRequest{Name: "w", Spec: spec})

		return err
	}
	// Control: the highest port and a prefix that parses are taken.
	require.NoError(t, create(&workspacewire.Spec{
		Ports:  []uint32{65535},
		Egress: []*workspacewire.EgressRule{{Prefix: "192.0.2.0/24"}},
	}))

	dial, err := rpc.Dial(t.Context())
	require.NoError(t, err)
	require.NoError(t, dial.Send(&workspacewire.DialRequest{Name: "w", Port: 65536}))
	_, dialErr := dial.Recv()

	for name, err := range map[string]error{
		"a port":             create(&workspacewire.Spec{Ports: []uint32{65536}}),
		"an egress port":     create(&workspacewire.Spec{Egress: []*workspacewire.EgressRule{{Prefix: "192.0.2.0/24", Ports: []*workspacewire.PortRange{{First: 1, Last: 65536}}}}}),
		"a prefix":           create(&workspacewire.Spec{Egress: []*workspacewire.EgressRule{{Prefix: "nowhere"}}}),
		"the port of a dial": dialErr,
	} {
		assert.Equal(t, "invalid", errorInfo(err).GetReason(), name)
	}
}

// large is longer than gRPC's default bound on a message, and no multiple of a chunk.
func large(b byte) []byte { return bytes.Repeat([]byte{b, b + 1, b + 2}, 2<<20) }

func TestData_PassesWholeBeyondOneMessage_WIRE5(t *testing.T) {
	provider := &scripted{
		result:  v1alpha1.ExecResult{ExitCode: 3, Stdout: large('a'), Stderr: large('d')},
		written: make(chan []byte, 1),
	}
	client := workspacewire.NewClient(serveProvider(t, provider))

	req := v1alpha1.ExecRequest{Command: []string{"cat", "-"}, Stdin: large('g'), Timeout: time.Minute}
	result, err := client.Exec(t.Context(), "w", req)
	require.NoError(t, err)
	assert.Equal(t, req, provider.exec)
	assert.Equal(t, provider.result, result)

	require.NoError(t, client.WriteFile(t.Context(), "w", "/workspace/f", large('j')))
	assert.Equal(t, large('j'), <-provider.written)

	fake := workspacewire.NewClient(serveProvider(t, workspacefake.New(v1alpha1.Capabilities{})))
	_, _, err = fake.Create(t.Context(), "w", v1alpha1.Spec{Image: referenceImage, Resources: resources})
	require.NoError(t, err)
	require.NoError(t, fake.WriteFile(t.Context(), "w", "/workspace/f", large('m')))
	content, err := fake.ReadFile(t.Context(), "w", "/workspace/f")
	require.NoError(t, err)
	assert.Equal(t, large('m'), content)
}

func TestData_NoMessageCarriesMoreThanAChunk_WIRE5(t *testing.T) {
	conn := serveProvider(t, &scripted{result: v1alpha1.ExecResult{Stdout: large('a')}})
	stream, err := workspacewire.NewProviderClient(conn).Exec(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&workspacewire.ExecRequest{Name: "w", Command: []string{"true"}}))
	require.NoError(t, stream.CloseSend())

	total := 0
	for {
		m, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		assert.LessOrEqual(t, len(m.GetStdout()), 1<<20)
		total += len(m.GetStdout())
	}
	assert.Equal(t, len(large('a')), total)
}

// ended reports when the server has finished a stream.
func ended(done chan struct{}) grpc.ServerOption {
	return grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		defer func() { done <- struct{}{} }()

		return h(srv, ss)
	})
}

func TestWriteFile_AStreamCutBeforeItsEndWritesNothing_WIRE5(t *testing.T) {
	provider := &scripted{written: make(chan []byte, 2)}
	done := make(chan struct{}, 2)
	endpoint := socket(t)
	listener, err := workspacewire.Listen(endpoint)
	require.NoError(t, err)
	server := grpc.NewServer(ended(done))
	workspacewire.Register(server, provider, workspacewire.Info{})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := workspacewire.Connect(endpoint)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	rpc := workspacewire.NewProviderClient(conn)
	message := &workspacewire.WriteFileRequest{Name: "w", Path: "/workspace/f", Content: []byte("half")}

	ctx, cancel := context.WithCancel(t.Context())
	cut, err := rpc.WriteFile(ctx)
	require.NoError(t, err)
	require.NoError(t, cut.Send(message))
	cancel()
	<-done
	assert.Empty(t, provider.written)

	// Control: the same message on a stream that is closed is written.
	whole, err := rpc.WriteFile(t.Context())
	require.NoError(t, err)
	require.NoError(t, whole.Send(message))
	_, err = whole.CloseAndRecv()
	require.NoError(t, err)
	assert.Len(t, provider.written, 1)
}

func TestDial_WIRE6(t *testing.T) {
	near, far := net.Pipe()
	provider := &scripted{dial: func(context.Context) (net.Conn, error) { return near, nil }}
	client := workspacewire.NewClient(serveProvider(t, provider))

	ctx, cancel := context.WithCancel(t.Context())
	conn, err := client.Dial(ctx, "w", 7)
	require.NoError(t, err)
	cancel() // the opening call's context does not bound the connection

	sent := large('p')
	go func() {
		got := make([]byte, len(sent))
		if _, err := io.ReadFull(far, got); err == nil {
			_, _ = far.Write(got)
		}
	}()
	go func() { _, _ = conn.Write(sent) }()
	got := make([]byte, len(sent))
	_, err = io.ReadFull(conn, got)
	require.NoError(t, err)
	assert.Equal(t, sent, got)

	// The caller closing closes the workspace's side.
	require.NoError(t, conn.Close())
	require.NoError(t, far.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = far.Read(got)
	assert.ErrorIs(t, err, io.EOF)
}

func TestDial_TheWorkspaceClosingEndsTheConnection_WIRE6(t *testing.T) {
	near, far := net.Pipe()
	provider := &scripted{dial: func(context.Context) (net.Conn, error) { return near, nil }}
	conn, err := workspacewire.NewClient(serveProvider(t, provider)).Dial(t.Context(), "w", 7)
	require.NoError(t, err)

	go func() {
		_, _ = far.Write([]byte("bye"))
		_ = far.Close()
	}()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	got, err := io.ReadAll(conn)
	require.NoError(t, err)
	assert.Equal(t, "bye", string(got))
}

func TestDial_ARefusalAndACancelledOpeningReturnNoConnection_WIRE6(t *testing.T) {
	cancelled := make(chan struct{})
	provider := &scripted{dial: func(context.Context) (net.Conn, error) { return nil, v1alpha1.ErrNotRunning }}
	client := workspacewire.NewClient(serveProvider(t, provider))
	_, err := client.Dial(t.Context(), "w", 7)
	assert.ErrorIs(t, err, v1alpha1.ErrNotRunning)

	provider.dial = func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		close(cancelled)

		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = client.Dial(ctx, "w", 7)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	select {
	case <-cancelled: // the call was cancelled at the implementation too
	case <-time.After(5 * time.Second):
		t.Fatal("the provider's Dial was not cancelled")
	}
}

func TestListenAndConnect_WIRE1_WIRE2(t *testing.T) {
	for _, endpoint := range []string{"tcp://127.0.0.1:1", "unix://relative.sock", "unix:///run/provider", "/run/p.sock"} {
		_, err := workspacewire.Connect(endpoint)
		assert.ErrorIs(t, err, v1alpha1.ErrInvalid, endpoint)
		_, err = workspacewire.Listen(endpoint)
		assert.ErrorIs(t, err, v1alpha1.ErrInvalid, endpoint)
	}

	endpoint := socket(t)
	path := endpoint[len("unix://"):]
	made := filepath.Join(filepath.Dir(path), "made", "p.sock")
	listener, err := workspacewire.Listen("unix://" + made)
	require.NoError(t, err)
	defer func() { assert.NoError(t, listener.Close()) }()
	info, err := os.Stat(made)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Stat(filepath.Dir(made))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	// A directory another account may enter is refused.
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o750))
	_, err = workspacewire.Listen(endpoint)
	assert.ErrorContains(t, err, "mode 750")
	require.NoError(t, os.Chmod(filepath.Dir(path), 0o700))

	// A file that is no socket is left as it is.
	require.NoError(t, os.WriteFile(path, []byte("kept"), 0o600))
	_, err = workspacewire.Listen(endpoint)
	assert.ErrorContains(t, err, "not a socket")

	// A socket an earlier process left is replaced.
	require.NoError(t, os.Remove(path))
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	require.NoError(t, err)
	stale.SetUnlinkOnClose(false)
	require.NoError(t, stale.Close())
	replaced, err := workspacewire.Listen(endpoint)
	require.NoError(t, err)
	assert.NoError(t, replaced.Close())
}
