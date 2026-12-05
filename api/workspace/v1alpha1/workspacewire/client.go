package workspacewire

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Client is a v1alpha1.Provider reached over a connection to an implementation, as Connect makes.
type Client struct {
	rpc ProviderClient
}

var _ v1alpha1.Provider = (*Client)(nil)

// NewClient returns the Provider served on conn.
func NewClient(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: NewProviderClient(conn)}
}

// Info answers who serves the endpoint. A caller holds a provider whose name is not the one it is
// configured with unavailable (WIRE-3).
func (c *Client) Info(ctx context.Context) (Info, error) {
	r, err := c.rpc.Info(ctx, &InfoRequest{})
	if err != nil {
		return Info{}, fromStatus(ctx, err)
	}

	return Info{Name: r.GetName(), SpecRelease: r.GetSpecRelease(), Version: r.GetVersion()}, nil
}

// Capabilities implements v1alpha1.Provider.
func (c *Client) Capabilities(ctx context.Context) (v1alpha1.Capabilities, error) {
	r, err := c.rpc.Capabilities(ctx, &CapabilitiesRequest{})
	if err != nil {
		return v1alpha1.Capabilities{}, fromStatus(ctx, err)
	}

	return v1alpha1.Capabilities{Snapshot: r.GetSnapshot(), Egress: r.GetEgress(), Stdin: r.GetStdin(), Labels: r.GetLabels(), PublicNetwork: r.GetPublicNetwork()}, nil
}

// Create implements v1alpha1.Provider.
func (c *Client) Create(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec) (v1alpha1.Workspace, bool, error) {
	r, err := c.rpc.Create(ctx, &CreateRequest{Name: string(name), Spec: specMessage(spec)})
	if err != nil {
		return v1alpha1.Workspace{}, false, fromStatus(ctx, err)
	}
	ws, err := workspaceValue(r.GetWorkspace())

	return ws, err == nil && r.GetCreated(), err
}

// Get implements v1alpha1.Provider.
func (c *Client) Get(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	r, err := c.rpc.Get(ctx, &GetRequest{Name: string(name)})
	if err != nil {
		return v1alpha1.Workspace{}, fromStatus(ctx, err)
	}

	return workspaceValue(r.GetWorkspace())
}

// List implements v1alpha1.Provider.
func (c *Client) List(ctx context.Context) ([]v1alpha1.Workspace, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.rpc.List(ctx, &ListRequest{})
	if err != nil {
		return nil, fromStatus(ctx, err)
	}
	all := []v1alpha1.Workspace{}
	for {
		r, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return all, nil
		}
		if err != nil {
			return nil, fromStatus(ctx, err)
		}
		ws, err := workspaceValue(r.GetWorkspace())
		if err != nil {
			return nil, err
		}
		all = append(all, ws)
	}
}

// Start implements v1alpha1.Provider.
func (c *Client) Start(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	r, err := c.rpc.Start(ctx, &StartRequest{Name: string(name)})
	if err != nil {
		return v1alpha1.Workspace{}, fromStatus(ctx, err)
	}

	return workspaceValue(r.GetWorkspace())
}

// Stop implements v1alpha1.Provider.
func (c *Client) Stop(ctx context.Context, name v1alpha1.Name, grace time.Duration) (v1alpha1.Workspace, error) {
	r, err := c.rpc.Stop(ctx, &StopRequest{Name: string(name), Grace: durationpb.New(grace)})
	if err != nil {
		return v1alpha1.Workspace{}, fromStatus(ctx, err)
	}

	return workspaceValue(r.GetWorkspace())
}

// Delete implements v1alpha1.Provider.
func (c *Client) Delete(ctx context.Context, name v1alpha1.Name) error {
	if _, err := c.rpc.Delete(ctx, &DeleteRequest{Name: string(name)}); err != nil {
		return fromStatus(ctx, err)
	}

	return nil
}

// Exec implements v1alpha1.Provider.
func (c *Client) Exec(ctx context.Context, name v1alpha1.Name, req v1alpha1.ExecRequest) (v1alpha1.ExecResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.rpc.Exec(ctx)
	if err != nil {
		return v1alpha1.ExecResult{}, fromStatus(ctx, err)
	}
	first := &ExecRequest{Name: string(name), Command: req.Command, Timeout: durationpb.New(req.Timeout)}
	first.Stdin = req.Stdin[:min(len(req.Stdin), maxChunk)]
	err = stream.Send(first)
	if err == nil {
		err = chunks(req.Stdin[len(first.Stdin):], func(b []byte) error { return stream.Send(&ExecRequest{Stdin: b}) })
	}
	if err == nil {
		err = stream.CloseSend()
	}
	// io.EOF says the provider ended the stream, and Recv answers why.
	if err != nil && !errors.Is(err, io.EOF) {
		return v1alpha1.ExecResult{}, fromStatus(ctx, err)
	}
	result := v1alpha1.ExecResult{Stdout: []byte{}, Stderr: []byte{}}
	exited := false
	for {
		r, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return v1alpha1.ExecResult{}, fromStatus(ctx, err)
		}
		result.Stdout = append(result.Stdout, r.GetStdout()...)
		result.Stderr = append(result.Stderr, r.GetStderr()...)
		if r.ExitCode != nil {
			result.ExitCode, exited = r.GetExitCode(), true
		}
	}
	if !exited {
		return v1alpha1.ExecResult{}, errors.New("workspace provider ended an exec without an exit code")
	}

	return result, nil
}

// ReadFile implements v1alpha1.Provider.
func (c *Client) ReadFile(ctx context.Context, name v1alpha1.Name, path string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.rpc.ReadFile(ctx, &ReadFileRequest{Name: string(name), Path: path})
	if err != nil {
		return nil, fromStatus(ctx, err)
	}
	content := []byte{}
	for {
		r, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return content, nil
		}
		if err != nil {
			return nil, fromStatus(ctx, err)
		}
		content = append(content, r.GetContent()...)
	}
}

// WriteFile implements v1alpha1.Provider.
func (c *Client) WriteFile(ctx context.Context, name v1alpha1.Name, path string, content []byte) error {
	// Cancelling on a failed send cuts the stream, so that the provider writes nothing.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.rpc.WriteFile(ctx)
	if err != nil {
		return fromStatus(ctx, err)
	}
	first := &WriteFileRequest{Name: string(name), Path: path, Content: content[:min(len(content), maxChunk)]}
	err = stream.Send(first)
	if err == nil {
		err = chunks(content[len(first.Content):], func(b []byte) error { return stream.Send(&WriteFileRequest{Content: b}) })
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fromStatus(ctx, err)
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fromStatus(ctx, err)
	}

	return nil
}

// closeGrace is how long a closed connection waits for the provider to end its stream, so that what
// was written reaches the workspace, before the stream is cancelled.
const closeGrace = 10 * time.Second

// Dial implements v1alpha1.Provider. ctx bounds the opening, not the connection (WIRE-6). A stream
// that breaks reads as the connection closed.
func (c *Client) Dial(ctx context.Context, name v1alpha1.Name, port uint16) (net.Conn, error) {
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	stream, err := c.open(streamCtx, name, port)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()

		return nil, fromStatus(ctx, err)
	}
	// A pipe gives the connection net.Conn's deadlines and closing.
	caller, carried := net.Pipe()
	go send(stream, carried, cancel)
	go func() {
		defer func() { _ = carried.Close() }()
		for {
			r, err := stream.Recv()
			if err != nil {
				cancel()

				return
			}
			// Once the caller has closed, what still arrives is read and dropped.
			_, _ = carried.Write(r.GetData())
		}
	}()

	return caller, nil
}

// open starts a Dial stream and waits for the provider to say the connection is open.
func (c *Client) open(ctx context.Context, name v1alpha1.Name, port uint16) (grpc.BidiStreamingClient[DialRequest, DialResponse], error) {
	stream, err := c.rpc.Dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&DialRequest{Name: string(name), Port: uint32(port)}); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if _, err := stream.Recv(); err != nil {
		return nil, err
	}

	return stream, nil
}

// send carries what the caller writes, and ends the caller's side once the connection closes.
func send(stream grpc.BidiStreamingClient[DialRequest, DialResponse], carried net.Conn, cancel context.CancelFunc) {
	buf := make([]byte, maxChunk)
	for {
		n, err := carried.Read(buf)
		if n > 0 && stream.Send(&DialRequest{Data: buf[:n]}) != nil {
			_ = carried.Close()

			return
		}
		if err != nil {
			_ = stream.CloseSend()
			time.AfterFunc(closeGrace, cancel)

			return
		}
	}
}

// Snapshot implements v1alpha1.Provider.
func (c *Client) Snapshot(ctx context.Context, name, of v1alpha1.Name) (v1alpha1.Snapshot, bool, error) {
	r, err := c.rpc.Snapshot(ctx, &SnapshotRequest{Name: string(name), Of: string(of)})
	if err != nil {
		return v1alpha1.Snapshot{}, false, fromStatus(ctx, err)
	}

	return snapshotValue(r.GetSnapshot()), r.GetCreated(), nil
}

// GetSnapshot implements v1alpha1.Provider.
func (c *Client) GetSnapshot(ctx context.Context, name v1alpha1.Name) (v1alpha1.Snapshot, error) {
	r, err := c.rpc.GetSnapshot(ctx, &GetSnapshotRequest{Name: string(name)})
	if err != nil {
		return v1alpha1.Snapshot{}, fromStatus(ctx, err)
	}

	return snapshotValue(r.GetSnapshot()), nil
}

// DeleteSnapshot implements v1alpha1.Provider.
func (c *Client) DeleteSnapshot(ctx context.Context, name v1alpha1.Name) error {
	if _, err := c.rpc.DeleteSnapshot(ctx, &DeleteSnapshotRequest{Name: string(name)}); err != nil {
		return fromStatus(ctx, err)
	}

	return nil
}
