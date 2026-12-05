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
)

// terminationReason is the shape of a condition's reason.
var terminationReason = regexp.MustCompile(`^[A-Z][A-Za-z]{0,63}$`)

// HostRunnerOptions configure the runner of the place's host child.
type HostRunnerOptions struct {
	// Executable is the garam-bot binary the child is run from.
	Executable string
	// Dir holds the child's files: the trust and the credential it reaches the daemon with, its
	// status and its termination message. It is made where it is missing.
	Dir string
	// InboxDir holds each Bot's inbox, one directory per Bot.
	InboxDir string
	// Output takes what the child writes to its stdout and stderr.
	Output io.Writer
	// Logger receives the child's starts and ends; slog.Default() where nil.
	Logger *slog.Logger
}

// HostRunner keeps the place's one host child, "garam-bot run", running, and serves it interface 9
// (ADR 0047 decision 8).
type HostRunner interface {
	// Run serves interface 9 and runs the host child, starting it again where it ends, until ctx
	// ends. It returns once the child has ended and the server is closed.
	Run(ctx context.Context)
}

type hostRunner struct {
	svc      Service
	opts     HostRunnerOptions
	listener net.Listener
	handler  http.Handler
	origin   string
}

// NewHostRunner listens for the host child and writes the trust it reaches the listener by. The
// caller runs the answer, which closes the listener.
func NewHostRunner(svc Service, opts HostRunnerOptions) (HostRunner, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the host directory: %w", err)
	}
	listener, origin, trust, err := ListenHosting(time.Now())
	if err != nil {
		return nil, err
	}
	r := &hostRunner{svc: svc, opts: opts, listener: listener, origin: origin}
	r.handler, err = NewHostingHandler(HostingOptions{Places: HostChild(svc), Origin: origin, Logger: opts.Logger})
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
	written := time.Now()

	command := exec.CommandContext(ctx, r.opts.Executable, "run",
		"--hosting-url", r.origin,
		"--hosting-trust-file", r.file("trust.pem"),
		"--hosting-credential-file", r.file("credential"),
		"--status-file", r.file("status.json"),
		"--inbox-dir", r.opts.InboxDir,
		"--termination-log", r.file("termination-log"))
	command.Stdout, command.Stderr = r.opts.Output, r.opts.Output
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = hostStopGrace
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
		ticker := time.NewTicker(credentialCheck)
		defer ticker.Stop()
		for {
			select {
			case <-ended:
				return
			case <-ticker.C:
				// Round(0) compares wall clocks: the monotonic clock stands still while a machine sleeps.
				if time.Now().Round(0).Sub(written.Round(0)) < credentialEvery {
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

func (r *hostRunner) writeCredential() error {
	credential, err := r.svc.Credential(HostingAudience, maxCredentialLife)
	if err != nil {
		return fmt.Errorf("issue the host child's credential: %w", err)
	}
	return replaceFile(r.file("credential"), []byte(credential))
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
