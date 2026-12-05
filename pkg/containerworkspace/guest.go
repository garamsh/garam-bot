package containerworkspace

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// The exit codes of the file helper (cmd/workspacefile): a read of a path that holds no file, a write
// whose path passes through a link, and a write the kernel cannot make without following one.
const (
	exitFileNotFound = 3
	exitLink         = 4
	exitUnsupported  = 5
)

// running returns the workspace's spec when it runs, ErrNotRunning when it does not.
func (p *Provider) running(ctx context.Context, name v1alpha1.Name) (v1alpha1.Spec, error) {
	ws, err := p.Get(ctx, name)
	if err != nil {
		return v1alpha1.Spec{}, err
	}
	if ws.Status.Phase != v1alpha1.PhaseRunning {
		return v1alpha1.Spec{}, fmt.Errorf("%w: %s is %s", v1alpha1.ErrNotRunning, name, ws.Status.Phase)
	}

	return ws.Spec, nil
}

// Exec runs one command in the workspace (EXEC-1). A command that outlives req.Timeout is an
// error, not a result, and is left running: the interface leaves that case open.
func (p *Provider) Exec(ctx context.Context, name v1alpha1.Name, req v1alpha1.ExecRequest) (v1alpha1.ExecResult, error) {
	if len(req.Command) == 0 {
		return v1alpha1.ExecResult{}, fmt.Errorf("%w: no command", v1alpha1.ErrInvalid)
	}
	if _, err := p.running(ctx, name); err != nil {
		return v1alpha1.ExecResult{}, err
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	return p.exec(ctx, p.objectName(name), req.Command, req.Stdin)
}

// ReadFile returns the file at path, read by the helper (FILE-1, FILE-2).
func (p *Provider) ReadFile(ctx context.Context, name v1alpha1.Name, path string) ([]byte, error) {
	if err := v1alpha1.CheckPath(path); err != nil {
		return nil, err
	}
	if _, err := p.running(ctx, name); err != nil {
		return nil, err
	}
	res, err := p.exec(ctx, p.objectName(name), []string{helperPath, "read", path}, nil)
	if err != nil {
		return nil, err
	}
	switch res.ExitCode {
	case 0:
		return res.Stdout, nil
	case exitFileNotFound:
		return nil, fmt.Errorf("%w: %s", v1alpha1.ErrFileNotFound, path)
	}

	return nil, fmt.Errorf("read %s: helper exit %d: %s", path, res.ExitCode, bytes.TrimSpace(res.Stderr))
}

// WriteFile replaces the file at path with content, written by the helper, which follows no link
// (FILE-1, FILE-3, FILE-4).
func (p *Provider) WriteFile(ctx context.Context, name v1alpha1.Name, path string, content []byte) error {
	if err := v1alpha1.CheckPath(path); err != nil {
		return err
	}
	if _, err := p.running(ctx, name); err != nil {
		return err
	}
	res, err := p.exec(ctx, p.objectName(name), []string{helperPath, "write", path}, content)
	if err != nil {
		return err
	}
	switch res.ExitCode {
	case 0:
		return nil
	case exitLink:
		return fmt.Errorf("%w: %s passes through a symbolic link", v1alpha1.ErrInvalid, path)
	case exitUnsupported:
		return fmt.Errorf("%w: write %s: %s", v1alpha1.ErrUnsupported, path, bytes.TrimSpace(res.Stderr))
	}

	return fmt.Errorf("write %s: helper exit %d: %s", path, res.ExitCode, bytes.TrimSpace(res.Stderr))
}

// exec runs command in the named container with stdin and returns its result whole.
func (p *Provider) exec(ctx context.Context, name string, command []string, stdin []byte) (v1alpha1.ExecResult, error) {
	attached, err := p.attach(ctx, name, command)
	if err != nil {
		return v1alpha1.ExecResult{}, err
	}
	defer attached.resp.Close()
	// Output and input run side by side, so a command that answers before it has read everything
	// is not left blocked on a full pipe.
	go func() {
		_, _ = attached.resp.Conn.Write(stdin)
		_ = attached.resp.CloseWrite()
	}()
	// Closing the connection is what ends the copy below when ctx does.
	stop := context.AfterFunc(ctx, func() { attached.resp.Close() })
	defer stop()
	var stdout, stderr bytes.Buffer
	_, err = stdcopy.StdCopy(&stdout, &stderr, attached.resp.Reader)
	if ctx.Err() != nil {
		return v1alpha1.ExecResult{}, fmt.Errorf("exec in %s: %w", name, ctx.Err())
	}
	if err != nil {
		return v1alpha1.ExecResult{}, fmt.Errorf("exec in %s: %w", name, err)
	}
	code, err := p.exitCode(ctx, attached.id)
	if err != nil {
		return v1alpha1.ExecResult{}, err
	}

	return v1alpha1.ExecResult{ExitCode: int32(code), Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
}

// exitCode waits for an exec whose output has ended to be over, and returns its exit code.
func (p *Provider) exitCode(ctx context.Context, id string) (int, error) {
	for {
		res, err := p.engine.ExecInspect(ctx, id, client.ExecInspectOptions{})
		if err != nil {
			return 0, fmt.Errorf("inspect exec: %w", err)
		}
		if !res.Running {
			return res.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

type attached struct {
	id   string
	resp client.ExecAttachResult
}

// attach starts command in the named container, attached to its three streams.
func (p *Provider) attach(ctx context.Context, name string, command []string) (attached, error) {
	created, err := p.engine.ExecCreate(ctx, name, client.ExecCreateOptions{AttachStdin: true, AttachStdout: true, AttachStderr: true, Cmd: command})
	if err != nil {
		return attached{}, fmt.Errorf("exec in %s: %w", name, err)
	}
	resp, err := p.engine.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return attached{}, fmt.Errorf("exec in %s: %w", name, err)
	}

	return attached{id: created.ID, resp: resp}, nil
}

// Dial opens a connection to one of the spec's ports (DIAL-1). Nothing reaches a workspace's
// network from outside it, so the connection is the file helper's dial in the container: its stdin
// and stdout are joined to the port.
func (p *Provider) Dial(ctx context.Context, name v1alpha1.Name, port uint16) (net.Conn, error) {
	spec, err := p.running(ctx, name)
	if err != nil {
		return nil, err
	}
	if !containsPort(spec.Ports, port) {
		return nil, fmt.Errorf("%w: port %d is not one of the spec's", v1alpha1.ErrInvalid, port)
	}
	// The exec outlives ctx, which bounds only its start.
	a, err := p.attach(ctx, p.objectName(name), []string{helperPath, "dial", strconv.Itoa(int(port))})
	if err != nil {
		return nil, err
	}

	caller, bridge := net.Pipe()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = stdcopy.StdCopy(bridge, io.Discard, a.resp.Reader)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(a.resp.Conn, bridge)
		_ = a.resp.CloseWrite()
		done <- struct{}{}
	}()
	go func() {
		// The first side to end ends the connection: the caller closes its end, or the helper
		// ends because the port or the caller did.
		<-done
		_ = bridge.Close()
		a.resp.Close()
	}()

	return caller, nil
}

func containsPort(ports []uint16, port uint16) bool {
	for _, p := range ports {
		if p == port {
			return true
		}
	}

	return false
}
