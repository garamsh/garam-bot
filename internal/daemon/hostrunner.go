package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

const (
	// credentialEvery is how old the host child's credential is when a new one replaces it, well
	// within its life of maxCredentialLife.
	credentialEvery = 20 * time.Minute
	// credentialCheck is how often the credential's age is looked at, so that one that ran out while
	// the machine slept is replaced soon after it wakes.
	credentialCheck = 10 * time.Second
	// hostStopGrace is how long a host child has after SIGTERM before it is killed. It flushes queued
	// task reports for 5 seconds at most.
	hostStopGrace = 15 * time.Second
	// A host child that ended is started again after hostRestartFirst, twice as long after each that
	// ran less than hostSteady, up to hostRestartMost.
	hostRestartFirst = time.Second
	hostRestartMost  = 30 * time.Second
	hostSteady       = time.Minute
	// maxTerminationBytes bounds what is read of the host child's termination message.
	maxTerminationBytes = 1 << 10
	// bindingCredentials is the directory, below the host directory, of the child's credentials for
	// the controller bindings' interface 6 servers.
	bindingCredentials = "binding-credentials"
	// connectorAudienceSuffix ends the audience of a binding's interface 6 server, after the binding's
	// name (interface 12's CRED-2). Each controller's is its own, so no controller can present at
	// another's server a credential it was sent.
	connectorAudienceSuffix = "-connector"
)

// terminationReason is the shape of a condition's reason.
var terminationReason = regexp.MustCompile(`^[A-Z][A-Za-z]{0,63}$`)

// HostRunnerOptions configure the runner of the place's host child.
type HostRunnerOptions struct {
	// Executable is the garam-bot binary the child is run from.
	Executable string
	// Dir holds the child's files: the trust and the credentials it is given, its
	// status and its termination message. It is made where it is missing.
	Dir string
	// InboxDir holds each Bot's inbox, one directory per Bot.
	InboxDir string
	// Output takes what the child writes to its stdout and stderr.
	Output io.Writer
	// Logger receives the child's starts and ends; slog.Default() where nil.
	Logger *slog.Logger
	// Workspaces is the provider the child's Bots reach their workspaces through, by interface 7.
	// Nil, the daemon serves none and the child is given no connector.
	Workspaces *WorkspaceProvider
}

// HostRunner keeps the place's one host child, "garam-bot run", running, and serves it interface 9
// and, with a workspace provider, interface 7 (ADR 0047 decision 8).
type HostRunner interface {
	// Run serves the child and runs the host child, starting it again where it ends, until ctx
	// ends. It returns once the child has ended and the server is closed.
	Run(ctx context.Context)
}

type hostRunner struct {
	svc      Service
	opts     HostRunnerOptions
	listener net.Listener
	handler  http.Handler
	origin   string
	// access serves interface 7, and is nil where the daemon links no workspace provider.
	access AccessServer
	// The constants of the same names, which a test shortens.
	credentialEvery, credentialCheck, stopGrace time.Duration
}

// NewHostRunner listens for the host child and writes the trust it reaches the listener by. The
// caller runs the answer, which closes the listener.
func NewHostRunner(svc Service, opts HostRunnerOptions) (HostRunner, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if err := os.MkdirAll(filepath.Join(opts.Dir, bindingCredentials), 0o700); err != nil {
		return nil, fmt.Errorf("make the host directory: %w", err)
	}
	listener, origin, trust, err := ListenHosting(time.Now())
	if err != nil {
		return nil, err
	}
	r := &hostRunner{svc: svc, opts: opts, listener: listener, origin: origin,
		credentialEvery: credentialEvery, credentialCheck: credentialCheck, stopGrace: hostStopGrace}
	r.handler, err = NewHostingHandler(HostingOptions{Places: HostChild(svc), Origin: origin, Logger: opts.Logger})
	if err == nil && opts.Workspaces != nil {
		r.access, err = NewAccessServer(AccessOptions{Places: HostWorkspaces(svc), Workspaces: *opts.Workspaces, Origin: origin, Logger: opts.Logger})
		if err == nil {
			// Both interfaces are one listener, apart by their paths.
			mux := http.NewServeMux()
			mux.Handle("/", r.handler)
			mux.Handle(access.PathPrefix, r.access)
			r.handler = mux
		}
	}
	if err == nil {
		err = replaceFile(r.file("trust.pem"), trust)
	}
	if err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return r, nil
}

func (r *hostRunner) file(name string) string { return filepath.Join(r.opts.Dir, name) }

func (r *hostRunner) Run(ctx context.Context) {
	// The server outlives ctx: a child that is stopping still reports to it.
	serving, stopServing := context.WithCancel(context.WithoutCancel(ctx))
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := Serve(serving, r.listener, r.handler); err != nil {
			r.opts.Logger.Error("the hosting server ended", "error", err)
		}
	}()
	defer func() {
		stopServing()
		<-served
	}()
	if r.access != nil {
		// Its dials, which the server's close leaves open, outlive ctx as the server does.
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			r.access.Run(serving)
		}()
		defer func() {
			stopServing()
			<-closed
		}()
	}
	// Linux ties a child's parent-death signal to the thread that started it, so this goroutine keeps
	// its thread for as long as it has a child.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	delay := hostRestartFirst
	for ctx.Err() == nil {
		started := time.Now()
		err := r.runChild(ctx)
		if ctx.Err() != nil {
			r.svc.SetHost(v1alpha1.HostStopped, "", "the daemon stopped the host child")
			return
		}
		reason, message := r.termination(err)
		r.svc.HostTerminated(reason, message)
		if time.Since(started) >= hostSteady {
			delay = hostRestartFirst
		}
		r.opts.Logger.Error("host child ended; starting it again", "reason", reason, "message", message, "after", delay.String())
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, hostRestartMost)
	}
}

// runChild runs one host child, a new instance (PLACE-1), until it ends, keeping its credential
// fresh. Once ctx ends it stops the child.
func (r *hostRunner) runChild(ctx context.Context) error {
	if err := os.Remove(r.file("termination-log")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the last termination message: %w", err)
	}
	instance := newUUID()
	// Running before the process is: a credential names a running instance only, and the child
	// reads one as it starts.
	r.svc.SetHost(v1alpha1.HostRunning, instance, "")
	if err := r.writeCredential(); err != nil {
		return err
	}
	if err := r.writeBindingCredentials(); err != nil {
		return err
	}
	written := time.Now()

	args := []string{"run",
		"--hosting-url", r.origin,
		"--hosting-trust-file", r.file("trust.pem"),
		"--hosting-credential-file", r.file("credential"),
		"--status-file", r.file("status.json"),
		"--binding-credential-dir", r.file(bindingCredentials),
		"--inbox-dir", r.opts.InboxDir,
		"--termination-log", r.file("termination-log")}
	if r.access != nil {
		args = append(args,
			"--connector-url", r.origin,
			"--connector-trust-file", r.file("trust.pem"),
			"--workspace-credential-file", r.file("workspace-credential"))
	}
	command := exec.CommandContext(ctx, r.opts.Executable, args...) //nolint:gosec // the daemon's own binary and files
	command.Stdout, command.Stderr = r.opts.Output, r.opts.Output
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = r.stopGrace
	stopWithParent(command)
	if err := command.Start(); err != nil {
		return fmt.Errorf("start the host child: %w", err)
	}
	r.opts.Logger.Info("host child started", "instance", instance, "pid", command.Process.Pid)

	// Wait stays on this goroutine's thread, which the child's parent-death signal is tied to.
	ended := make(chan struct{})
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		ticker := time.NewTicker(r.credentialCheck)
		defer ticker.Stop()
		for {
			select {
			case <-ended:
				return
			case <-ticker.C:
				// Every check: a binding's server takes a credential once for a Bot, and refuses one issued
				// before it started, and a binding may be new.
				if err := r.writeBindingCredentials(); err != nil {
					r.opts.Logger.Error("host child's binding credentials not replaced", "error", err)
				}
				// Round(0) compares wall clocks: the monotonic clock stands still while a machine sleeps.
				if time.Now().Round(0).Sub(written.Round(0)) < r.credentialEvery {
					continue
				}
				if err := r.writeCredential(); err != nil {
					r.opts.Logger.Error("host child's credential not replaced", "error", err)
					continue
				}
				written = time.Now()
			}
		}
	}()
	err := command.Wait()
	close(ended)
	<-refreshed
	return err
}

// writeCredential replaces the child's credentials, one of each interface's audience.
func (r *hostRunner) writeCredential() error {
	files := map[string]string{HostingAudience: "credential"}
	if r.access != nil {
		files[WorkspaceAudience] = "workspace-credential"
	}
	for audience, name := range files {
		credential, err := r.svc.Credential(audience, maxCredentialLife)
		if err != nil {
			return fmt.Errorf("issue the host child's %s credential: %w", audience, err)
		}
		if err := replaceFile(r.file(name), []byte(credential)); err != nil {
			return err
		}
	}
	return nil
}

// writeBindingCredentials replaces the child's credential for each binding's interface 6 server.
func (r *hostRunner) writeBindingCredentials() error {
	for _, b := range r.svc.Bindings() {
		credential, err := r.svc.Credential(b.Name+connectorAudienceSuffix, maxCredentialLife)
		if err != nil {
			return fmt.Errorf("issue the host child's credential for binding %s: %w", b.Name, err)
		}
		if err := replaceFile(filepath.Join(r.file(bindingCredentials), b.Name), []byte(credential)); err != nil {
			return err
		}
	}
	return nil
}

// termination is the reason and message a host child that ended with err gave: its termination
// message, "<Reason>: <message>", or no reason and err where it wrote none.
func (r *hostRunner) termination(err error) (reason, message string) {
	message = "the host child ended"
	if err != nil {
		message = err.Error()
	}
	f, openErr := os.Open(r.file("termination-log"))
	if openErr != nil {
		return "", message
	}
	defer func() { _ = f.Close() }()
	data, readErr := io.ReadAll(io.LimitReader(f, maxTerminationBytes))
	if readErr != nil {
		return "", message
	}
	given, rest, found := strings.Cut(string(data), ": ")
	if !found || !terminationReason.MatchString(given) {
		return "", message
	}
	return given, strings.ToValidUTF8(rest, "")
}

// replaceFile writes data at path, readable by the daemon's account alone, so that a reader sees the
// old content or the new and no part of either.
func replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, errors.Join(err, os.Remove(f.Name())))
	}
	return nil
}
