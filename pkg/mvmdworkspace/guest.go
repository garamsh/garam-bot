package mvmdworkspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"syscall"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// writeChunk bounds one message of a file write, under gRPC's default of 4 MiB.
const writeChunk = 1 << 20

// running returns the Machine and spec of a workspace that runs, or ErrNotRunning (RUN-1).
func (p *Provider) running(ctx context.Context, name v1alpha1.Name) (*mvmd.Machine, v1alpha1.Spec, error) {
	m, spec, err := p.record(ctx, name)
	if err != nil {
		return nil, v1alpha1.Spec{}, err
	}
	if m.GetState() != mvmd.MachineState_MACHINE_STATE_RUNNING {
		return nil, v1alpha1.Spec{}, fmt.Errorf("%w: %s is %s", v1alpha1.ErrNotRunning, name, statusOf(m).Phase)
	}

	return m, spec, nil
}

// Exec runs a command in the Machine and reads its output to the end (EXEC-1). A command past
// its timeout is killed and is an error.
func (p *Provider) Exec(ctx context.Context, name v1alpha1.Name, req v1alpha1.ExecRequest) (v1alpha1.ExecResult, error) {
	if len(req.Command) == 0 {
		return v1alpha1.ExecResult{}, fmt.Errorf("%w: no command", v1alpha1.ErrInvalid)
	}
	for _, arg := range req.Command {
		if err := text("a command argument", arg); err != nil {
			return v1alpha1.ExecResult{}, err
		}
	}
	if len(req.Stdin) > 0 {
		return v1alpha1.ExecResult{}, fmt.Errorf("%w: mvmd's Exec takes no input", v1alpha1.ErrUnsupported)
	}
	if _, _, err := p.running(ctx, name); err != nil {
		return v1alpha1.ExecResult{}, err
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	id, execID := p.id(name), rand.Text()
	if _, err := p.client.Exec(ctx, &mvmd.ExecRequest{ExecId: execID, RequestId: rand.Text(), MachineId: id, Command: req.Command}); err != nil {
		return v1alpha1.ExecResult{}, translate("exec", err)
	}
	var stdout, stderr bytes.Buffer
	record, err := mvmd.ReadExecOutput(ctx, p.client, id, execID, 0, func(c *mvmd.OutputChunk) error {
		if c.GetStream() == mvmd.OutputStream_OUTPUT_STREAM_STDERR {
			stderr.Write(c.GetData())
		} else {
			stdout.Write(c.GetData())
		}

		return nil
	})
	if ctx.Err() != nil {
		_, killErr := p.client.SignalExec(context.WithoutCancel(ctx), &mvmd.SignalExecRequest{MachineId: id, ExecId: execID, Signal: int32(syscall.SIGKILL)})

		return v1alpha1.ExecResult{}, errors.Join(fmt.Errorf("exec: %w", ctx.Err()), killErr)
	}
	if err != nil {
		return v1alpha1.ExecResult{}, translate("read the exec's output", err)
	}
	if record.GetStatus() != mvmd.ExecStatus_EXEC_STATUS_EXITED {
		return v1alpha1.ExecResult{}, fmt.Errorf("exec: %s: %s", record.GetStatus(), record.GetReason())
	}
	code := record.GetExitCode()
	if signal := record.GetTermSignal(); signal != 0 {
		code = 128 + signal
	}

	return v1alpha1.ExecResult{ExitCode: code, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
}

// guestPath refuses a path CheckPath or mvmd's strings refuse (FILE-1).
func guestPath(path string) error {
	if err := v1alpha1.CheckPath(path); err != nil {
		return err
	}

	return text("the path", path)
}

// ReadFile returns the file at path (FILE-1, FILE-2).
func (p *Provider) ReadFile(ctx context.Context, name v1alpha1.Name, path string) ([]byte, error) {
	if err := guestPath(path); err != nil {
		return nil, err
	}
	if _, _, err := p.running(ctx, name); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := p.client.ReadFile(ctx, &mvmd.ReadFileRequest{MachineId: p.id(name), Path: path})
	if err != nil {
		return nil, translate("read "+path, err)
	}
	content := []byte{}
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return content, nil
		}
		// mvmd rejects a read of what is no regular file, which holds no file either.
		if kind := mvmd.KindOf(err); kind == mvmd.OutcomeKind_OUTCOME_KIND_NOT_FOUND || kind == mvmd.OutcomeKind_OUTCOME_KIND_REJECTED {
			return nil, fmt.Errorf("%w: %s: %v", v1alpha1.ErrFileNotFound, path, err)
		}
		if err != nil {
			return nil, translate("read "+path, err)
		}
		content = append(content, part.GetChunk()...)
	}
}

// WriteFile replaces the file at path with content (FILE-1, FILE-3, FILE-4). It refuses every
// write with ErrUnsupported until mvmd's own follows no link and makes the directories.
func (p *Provider) WriteFile(ctx context.Context, name v1alpha1.Name, path string, content []byte) error {
	if err := guestPath(path); err != nil {
		return err
	}
	if _, _, err := p.running(ctx, name); err != nil {
		return err
	}
	if !p.writes {
		return fmt.Errorf("%w: mvmd's write follows symbolic links until mvmd#854 is released", v1alpha1.ErrUnsupported)
	}
	// A stream this call leaves is cancelled, so that mvmd writes nothing.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := p.client.WriteFile(ctx)
	if err != nil {
		return translate("write "+path, err)
	}
	parts := []*mvmd.WriteFileRequest{{Part: &mvmd.WriteFileRequest_Start{Start: &mvmd.WriteFileStart{MachineId: p.id(name), Path: path}}}}
	for chunk := range slices.Chunk(content, writeChunk) {
		parts = append(parts, &mvmd.WriteFileRequest{Part: &mvmd.WriteFileRequest_Chunk{Chunk: chunk}})
	}
	for _, part := range parts {
		// A send mvmd ended answers io.EOF, and CloseAndRecv holds why.
		if err := stream.Send(part); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return translate("write "+path, err)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return translate("write "+path, err)
	}

	return nil
}

// Dial connects to a port of the spec at the Machine's address, which the ingress rule opens to
// the host (DIAL-1).
func (p *Provider) Dial(ctx context.Context, name v1alpha1.Name, port uint16) (net.Conn, error) {
	m, spec, err := p.running(ctx, name)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(spec.Ports, port) {
		return nil, fmt.Errorf("%w: port %d is not one of the spec's", v1alpha1.ErrInvalid, port)
	}
	for _, held := range m.GetAddresses() {
		addr, err := netip.ParseAddr(held)
		if err != nil {
			return nil, fmt.Errorf("dial %s: Machine address %q: %w", name, held, err)
		}
		if addr.Is4() == p.cfg.Gateway.Is4() {
			conn, err := p.dialer(ctx, "tcp", net.JoinHostPort(held, strconv.Itoa(int(port))))
			if err != nil {
				return nil, fmt.Errorf("dial %s port %d: %w", name, port, err)
			}

			return conn, nil
		}
	}

	return nil, fmt.Errorf("dial %s: the Machine has no address of the gateway's family", name)
}
