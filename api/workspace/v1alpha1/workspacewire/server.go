package workspacewire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"

	"google.golang.org/grpc"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Register serves p on s. info is what Info answers (WIRE-3). An endpoint is one caller's, so p is
// that caller's alone (WIRE-2).
func Register(s grpc.ServiceRegistrar, p v1alpha1.Provider, info Info) {
	RegisterProviderServer(s, &server{provider: p, info: info})
}

// Info is who serves an endpoint.
type Info struct {
	// Name is the provider's name, which the caller is configured with.
	Name string
	// SpecRelease is the release of v1alpha1's specification the provider serves.
	SpecRelease string
	// Version is the provider's own, free text.
	Version string
}

type server struct {
	UnimplementedProviderServer
	provider v1alpha1.Provider
	info     Info
}

func (s *server) Info(context.Context, *InfoRequest) (*InfoResponse, error) {
	return &InfoResponse{Name: s.info.Name, SpecRelease: s.info.SpecRelease, Version: s.info.Version}, nil
}

func (s *server) Capabilities(ctx context.Context, _ *CapabilitiesRequest) (*CapabilitiesResponse, error) {
	caps, err := s.provider.Capabilities(ctx)
	if err != nil {
		return nil, toStatus(err)
	}

	return &CapabilitiesResponse{Snapshot: caps.Snapshot, Egress: caps.Egress, Stdin: caps.Stdin, Labels: caps.Labels, PublicNetwork: caps.PublicNetwork}, nil
}

func (s *server) Create(ctx context.Context, r *CreateRequest) (*CreateResponse, error) {
	spec, err := specValue(r.GetSpec())
	if err != nil {
		return nil, toStatus(err)
	}
	ws, created, err := s.provider.Create(ctx, v1alpha1.Name(r.GetName()), spec)
	if err != nil {
		return nil, toStatus(err)
	}

	return &CreateResponse{Workspace: workspaceMessage(ws), Created: created}, nil
}

func (s *server) Get(ctx context.Context, r *GetRequest) (*GetResponse, error) {
	ws, err := s.provider.Get(ctx, v1alpha1.Name(r.GetName()))
	if err != nil {
		return nil, toStatus(err)
	}

	return &GetResponse{Workspace: workspaceMessage(ws)}, nil
}

func (s *server) List(_ *ListRequest, stream grpc.ServerStreamingServer[ListResponse]) error {
	all, err := s.provider.List(stream.Context())
	if err != nil {
		return toStatus(err)
	}
	for _, ws := range all {
		if err := stream.Send(&ListResponse{Workspace: workspaceMessage(ws)}); err != nil {
			return err
		}
	}

	return nil
}

func (s *server) Start(ctx context.Context, r *StartRequest) (*StartResponse, error) {
	ws, err := s.provider.Start(ctx, v1alpha1.Name(r.GetName()))
	if err != nil {
		return nil, toStatus(err)
	}

	return &StartResponse{Workspace: workspaceMessage(ws)}, nil
}

func (s *server) Stop(ctx context.Context, r *StopRequest) (*StopResponse, error) {
	ws, err := s.provider.Stop(ctx, v1alpha1.Name(r.GetName()), r.GetGrace().AsDuration())
	if err != nil {
		return nil, toStatus(err)
	}

	return &StopResponse{Workspace: workspaceMessage(ws)}, nil
}

func (s *server) Delete(ctx context.Context, r *DeleteRequest) (*DeleteResponse, error) {
	if err := s.provider.Delete(ctx, v1alpha1.Name(r.GetName())); err != nil {
		return nil, toStatus(err)
	}

	return &DeleteResponse{}, nil
}

// Exec runs the command once the caller has closed its side, with every stdin chunk (WIRE-5).
func (s *server) Exec(stream grpc.BidiStreamingServer[ExecRequest, ExecResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return noFirstMessage(err)
	}
	req := v1alpha1.ExecRequest{Command: first.GetCommand(), Stdin: first.GetStdin(), Timeout: first.GetTimeout().AsDuration()}
	for {
		next, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		req.Stdin = append(req.Stdin, next.GetStdin()...)
	}
	result, err := s.provider.Exec(stream.Context(), v1alpha1.Name(first.GetName()), req)
	if err != nil {
		return toStatus(err)
	}
	if err := chunks(result.Stdout, func(b []byte) error { return stream.Send(&ExecResponse{Stdout: b}) }); err != nil {
		return err
	}
	if err := chunks(result.Stderr, func(b []byte) error { return stream.Send(&ExecResponse{Stderr: b}) }); err != nil {
		return err
	}

	return stream.Send(&ExecResponse{ExitCode: &result.ExitCode})
}

func (s *server) ReadFile(r *ReadFileRequest, stream grpc.ServerStreamingServer[ReadFileResponse]) error {
	content, err := s.provider.ReadFile(stream.Context(), v1alpha1.Name(r.GetName()), r.GetPath())
	if err != nil {
		return toStatus(err)
	}

	return chunks(content, func(b []byte) error { return stream.Send(&ReadFileResponse{Content: b}) })
}

// WriteFile writes only a stream the caller closed: one cut before that fails Recv with an error
// other than io.EOF, and nothing is written (WIRE-5).
func (s *server) WriteFile(stream grpc.ClientStreamingServer[WriteFileRequest, WriteFileResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return noFirstMessage(err)
	}
	content := first.GetContent()
	for {
		next, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		content = append(content, next.GetContent()...)
	}
	if err := s.provider.WriteFile(stream.Context(), v1alpha1.Name(first.GetName()), first.GetPath(), content); err != nil {
		return toStatus(err)
	}

	return stream.SendAndClose(&WriteFileResponse{})
}

// Dial opens the provider's connection, says so, and carries its bytes until either side ends
// (WIRE-6).
func (s *server) Dial(stream grpc.BidiStreamingServer[DialRequest, DialResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return noFirstMessage(err)
	}
	value, err := port(first.GetPort())
	if err != nil {
		return toStatus(err)
	}
	conn, err := s.provider.Dial(stream.Context(), v1alpha1.Name(first.GetName()), value)
	if err != nil {
		return toStatus(err)
	}
	defer func() { _ = conn.Close() }()
	if err := stream.Send(&DialResponse{}); err != nil {
		return err
	}
	// It ends once the stream does, which returning from here does at the latest.
	go receive(stream, conn)

	buf := make([]byte, maxChunk)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&DialResponse{Data: buf[:n]}); sendErr != nil {
				return sendErr
			}
		}
		// The connection ended, from either side: ending the stream is what says so.
		if err != nil {
			return nil
		}
	}
}

// receive writes what the caller sends to conn, and closes conn once the caller's side ends.
func receive(stream grpc.BidiStreamingServer[DialRequest, DialResponse], conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for {
		m, err := stream.Recv()
		if err != nil {
			return
		}
		if _, err := conn.Write(m.GetData()); err != nil {
			return
		}
	}
}

// noFirstMessage is the answer to a stream that ended or broke before naming what it asks.
func noFirstMessage(err error) error {
	if errors.Is(err, io.EOF) {
		return toStatus(fmt.Errorf("%w: a stream with no message", v1alpha1.ErrInvalid))
	}

	return err
}

func (s *server) Snapshot(ctx context.Context, r *SnapshotRequest) (*SnapshotResponse, error) {
	snap, created, err := s.provider.Snapshot(ctx, v1alpha1.Name(r.GetName()), v1alpha1.Name(r.GetOf()))
	if err != nil {
		return nil, toStatus(err)
	}

	return &SnapshotResponse{Snapshot: snapshotMessage(snap), Created: created}, nil
}

func (s *server) GetSnapshot(ctx context.Context, r *GetSnapshotRequest) (*GetSnapshotResponse, error) {
	snap, err := s.provider.GetSnapshot(ctx, v1alpha1.Name(r.GetName()))
	if err != nil {
		return nil, toStatus(err)
	}

	return &GetSnapshotResponse{Snapshot: snapshotMessage(snap)}, nil
}

func (s *server) DeleteSnapshot(ctx context.Context, r *DeleteSnapshotRequest) (*DeleteSnapshotResponse, error) {
	if err := s.provider.DeleteSnapshot(ctx, v1alpha1.Name(r.GetName())); err != nil {
		return nil, toStatus(err)
	}

	return &DeleteSnapshotResponse{}, nil
}
