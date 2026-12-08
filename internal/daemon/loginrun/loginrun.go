// Package loginrun runs a harness's own login and its own check in a container of the harness's image,
// against a staging copy of the place's login store, and swaps the copy in only when the run exits 0
// (ADR 0058, interface 12 LOGIN-2 to LOGIN-8). It is the production daemon.LoginHarness; the
// conformance fixture keeps a stand-in instead.
//
// The daemon never reads a credential: the harness writes it into the staging copy, and the daemon
// only ever copies folders and reads the address the harness prints and the account its check names
// (LOGIN-7). The store is a folder of the engine's host, owned by the harness image's uid 65532, so
// the daemon's account reaches it only through these engine runs.
package loginrun

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// loginPath is where a login run sees the store, and what the harness reads as CLAUDE_CONFIG_DIR. It
// is the same target a workspace mounts the store at (containerworkspace.LoginPath).
const loginPath = "/claude-login"

// stagingMount and stateMount are where a staging run sees the daemon's state directory and the
// store. stagingName is the staging copy's folder under the state directory.
const (
	stateMount  = "/state"
	storeMount  = "/store"
	stagingName = "login-staging"
)

// harnessUser is the uid the harness image runs as, and the owner of the store and its staging copy
// (LOGIN-4, ADR 0058).
const harnessUser = "65532:65532"

// Config is what a runner is given.
type Config struct {
	// Harness is the harness's name, as interface 2 names it.
	Harness string
	// Image is the harness's image, as --workspace-image names it.
	Image string
	// Store is the place's login store, --user-login-dir.
	Store string
	// StateDir is the daemon's state directory, under which the staging copy is made.
	StateDir string
	// EngineHost is the container engine's socket, as --container-host names it; empty, the
	// environment decides as the docker CLI's does.
	EngineHost string
	// Logger receives what a run reports; slog.Default() where nil.
	Logger *slog.Logger
}

// New returns the production daemon.LoginHarness for cfg. It does not reach the engine.
func New(cfg Config) (daemon.LoginHarness, error) {
	if cfg.Harness == "" || cfg.Image == "" || cfg.Store == "" || cfg.StateDir == "" {
		return nil, errors.New("loginrun: a harness, an image, a store and a state directory are required")
	}
	if !filepath.IsAbs(cfg.Store) || !filepath.IsAbs(cfg.StateDir) {
		return nil, errors.New("loginrun: the store and the state directory are absolute paths")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	opts := []client.Opt{client.FromEnv}
	if cfg.EngineHost != "" {
		opts = append(opts, client.WithHost(cfg.EngineHost))
	}
	engine, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("loginrun: engine client: %w", err)
	}
	return &harness{cfg: cfg, engine: &dockerEngine{client: engine}}, nil
}

// harness runs one harness's own login and check (LOGIN-2, LOGIN-4).
type harness struct {
	cfg    Config
	engine engine
}

// Harness is the harness's name.
func (h *harness) Harness() string { return h.cfg.Harness }

// staging is the staging copy's host path, a folder of the daemon's state directory.
func (h *harness) staging() string { return filepath.Join(h.cfg.StateDir, stagingName) }

// Check runs the harness's own check of its login and reports what it finds (LOGIN-2). A run that
// fails, or output it cannot read, is answered unknown.
func (h *harness) Check(ctx context.Context) (state, account string, err error) {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"claude", "auth", "status"},
		env:     []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=" + loginPath},
		mounts:  []bind{{source: h.cfg.Store, target: loginPath, readOnly: true}},
		network: true,
	})
	if err != nil {
		return v1alpha1.LoginUnknown, "", err
	}
	if code != 0 {
		// The check ran and failed: unknown, not an error (LOGIN-2).
		return v1alpha1.LoginUnknown, "", nil
	}
	state, account = parseCheck(out)
	return state, account, nil
}

// SignIn starts the harness's own login against a staging copy of the store and answers the address
// it prints (LOGIN-4, LOGIN-5).
func (h *harness) SignIn(ctx context.Context) (daemon.LoginSignIn, error) {
	if err := h.stage(ctx); err != nil {
		return nil, err
	}
	proc, err := h.engine.start(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"claude", "setup-token"},
		env:     []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=" + loginPath},
		mounts:  []bind{{source: h.staging(), target: loginPath}},
		network: true,
	})
	if err != nil {
		return nil, err
	}
	s := &signIn{harness: h, proc: proc, url: make(chan string, 1), done: make(chan struct{})}
	go s.read()
	select {
	case s.address = <-s.url:
		return s, nil
	case <-s.done:
		// The run ended; an address it printed just before that may still be waiting.
		select {
		case s.address = <-s.url:
			return s, nil
		default:
			return nil, errors.New("the harness's login ended before it printed an address")
		}
	case <-ctx.Done():
		s.End()
		return nil, ctx.Err()
	}
}

// stage makes the staging copy with an engine run: the daemon's account cannot write a folder owned
// by the image's uid, so the engine makes it and copies the store into it (LOGIN-4, ADR 0058).
func (h *harness) stage(ctx context.Context) error {
	staging := stateMount + "/" + stagingName
	script := "rm -rf " + staging + " && install -d -m 0700 -o 65532 -g 65532 " + staging +
		" && cp -a " + storeMount + "/. " + staging + "/"
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: "0:0",
		command: []string{"/bin/sh", "-c", script},
		mounts: []bind{
			{source: h.cfg.StateDir, target: stateMount},
			{source: h.cfg.Store, target: storeMount, readOnly: true},
		},
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("stage the login store: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// swap replaces the store with the staging copy, with an engine run, and removes the staging copy.
// Only a session that succeeded reaches it (LOGIN-4, LOGIN-8).
func (h *harness) swap(ctx context.Context) error {
	staging := stateMount + "/" + stagingName
	script := "cp -a " + staging + "/. " + storeMount + "/ && rm -rf " + staging
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: "0:0",
		command: []string{"/bin/sh", "-c", script},
		mounts: []bind{
			{source: h.cfg.StateDir, target: stateMount},
			{source: h.cfg.Store, target: storeMount},
		},
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("swap the login store: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// signIn is one running sign-in (LOGIN-4). It reads the address the harness prints and hands the
// harness the code the person pasted once (LOGIN-5, LOGIN-6).
type signIn struct {
	harness *harness
	proc    process
	address string

	url  chan string
	done chan struct{}
	once sync.Once
}

// read scans the harness's output for the first https address, and discards the rest, until the run
// ends (LOGIN-5, LOGIN-7).
func (s *signIn) read() {
	defer close(s.done)
	scanner := bufio.NewScanner(s.proc.output())
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	found := false
	for scanner.Scan() {
		if found {
			continue
		}
		if address, ok := httpsAddress(scanner.Text()); ok {
			found = true
			s.url <- address
		}
	}
}

// URL is the address the harness printed (LOGIN-5).
func (s *signIn) URL() string { return s.address }

// Code hands the harness the code and waits for the run to end (LOGIN-6). It reports the account the
// harness names and whether the run exited 0 and the staging copy was swapped into the store.
func (s *signIn) Code(code string) (account string, ok bool) {
	stdin := s.proc.stdin()
	if stdin == nil {
		return "", false
	}
	// The code is written once and never kept (LOGIN-6, LOGIN-7).
	if _, err := io.WriteString(stdin, code+"\n"); err != nil {
		return "", false
	}
	_ = stdin.Close()
	status, err := s.proc.wait()
	if err != nil || status != 0 {
		return "", false
	}
	if err := s.harness.swap(context.WithoutCancel(context.Background())); err != nil {
		s.harness.cfg.Logger.Error("swap the place's login store", "error", err)
		return "", false
	}
	return "", true
}

// End ends the run, leaving the store as it was (LOGIN-8).
func (s *signIn) End() {
	s.once.Do(func() {
		if s.proc != nil {
			_ = s.proc.end()
		}
	})
}

// oneLine is out as one line, for a message that must not carry the harness's output (LOGIN-7).
func oneLine(out []byte) string {
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if len(line) > 200 {
		line = line[:200]
	}
	return line
}

// httpsAddress is the first https address line holds, and whether it holds one (LOGIN-5).
func httpsAddress(line string) (string, bool) {
	for _, field := range strings.Fields(line) {
		field = strings.Trim(field, `"'()[]<>,`)
		if strings.HasPrefix(field, "https://") {
			return field, true
		}
	}
	return "", false
}

// parseCheck reads the state and account a harness's check printed (LOGIN-2). It reads the JSON the
// Claude Code CLI's `auth status` prints, and a plain word otherwise.
func parseCheck(out []byte) (state, account string) {
	var status struct {
		LoggedIn bool   `json:"loggedIn"`
		Email    string `json:"email"`
		Account  string `json:"account"`
	}
	if err := json.Unmarshal(out, &status); err == nil {
		switch {
		case status.LoggedIn:
			return v1alpha1.LoginLoggedIn, cmp.Or(status.Email, status.Account)
		case strings.TrimSpace(string(out)) != "":
			return v1alpha1.LoginMissing, ""
		}
	}
	lower := strings.ToLower(string(out))
	switch {
	case strings.Contains(lower, "expired"):
		return v1alpha1.LoginExpired, ""
	case strings.Contains(lower, "not logged"):
		return v1alpha1.LoginMissing, ""
	case strings.Contains(lower, "loggedin") || strings.Contains(lower, "logged in"):
		return v1alpha1.LoginLoggedIn, ""
	default:
		return v1alpha1.LoginMissing, ""
	}
}

// spec is one container a login run makes.
type spec struct {
	image   string
	user    string
	command []string
	env     []string
	mounts  []bind
	network bool
}

// bind is one host folder a login run mounts.
type bind struct {
	source   string
	target   string
	readOnly bool
}

// process is a running container a login run holds (LOGIN-4).
type process interface {
	output() io.Reader
	stdin() io.WriteCloser
	wait() (int, error)
	end() error
}

// engine makes and runs the one-off containers a login needs. The daemon injects the container
// engine's own; a test injects a stand-in.
type engine interface {
	// run runs one container to completion and answers its exit code and its combined output.
	run(ctx context.Context, c spec) (int, []byte, error)
	// start starts one container and answers a handle to its streams.
	start(ctx context.Context, c spec) (process, error)
}

// dockerEngine is the engine over the container engine's API.
type dockerEngine struct {
	client *client.Client
}

func (e *dockerEngine) run(ctx context.Context, c spec) (int, []byte, error) {
	id, err := e.create(ctx, c, false)
	if err != nil {
		return 0, nil, err
	}
	defer e.remove(context.WithoutCancel(ctx), id)
	if _, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return 0, nil, fmt.Errorf("start the login run: %w", err)
	}
	status, err := e.wait(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	logs, err := e.client.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return status, nil, fmt.Errorf("read the login run's output: %w", err)
	}
	defer logs.Close()
	out, err := io.ReadAll(logs)
	if err != nil {
		return status, nil, fmt.Errorf("read the login run's output: %w", err)
	}
	return status, out, nil
}

func (e *dockerEngine) start(ctx context.Context, c spec) (process, error) {
	id, err := e.create(ctx, c, true)
	if err != nil {
		return nil, err
	}
	if _, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		e.remove(context.WithoutCancel(ctx), id)
		return nil, fmt.Errorf("start the login run: %w", err)
	}
	// Logs replays what the run printed before the attach, so no address it printed early is missed.
	attached, err := e.client.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true, Logs: true})
	if err != nil {
		e.remove(context.WithoutCancel(ctx), id)
		return nil, fmt.Errorf("attach to the login run: %w", err)
	}
	return &dockerProcess{engine: e, id: id, conn: attached.Conn, reader: attached.Reader, closeWrite: attached.CloseWrite, close: attached.Close}, nil
}

// create makes the container. A login run opens standard input and takes it once.
func (e *dockerEngine) create(ctx context.Context, c spec, stdin bool) (string, error) {
	mounts := make([]mount.Mount, 0, len(c.mounts))
	for _, b := range c.mounts {
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: b.source, Target: b.target, ReadOnly: b.readOnly})
	}
	mode := container.NetworkMode("none")
	if c.network {
		mode = container.NetworkMode("bridge")
	}
	config := &container.Config{
		Image:      c.image,
		User:       c.user,
		Cmd:        c.command,
		Env:        c.env,
		OpenStdin:  stdin,
		StdinOnce:  stdin,
		WorkingDir: "/",
	}
	host := &container.HostConfig{
		NetworkMode:    mode,
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: false,
		Mounts:         mounts,
	}
	created, err := e.client.ContainerCreate(ctx, client.ContainerCreateOptions{Config: config, HostConfig: host})
	if err != nil {
		return "", fmt.Errorf("make the login run: %w", err)
	}
	return created.ID, nil
}

// wait waits for the container to end and answers its exit code.
func (e *dockerEngine) wait(ctx context.Context, id string) (int, error) {
	wait := e.client.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case res := <-wait.Result:
		return int(res.StatusCode), nil
	case err := <-wait.Error:
		return 0, fmt.Errorf("wait for the login run: %w", err)
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// remove removes the container, and never a failure of the caller's.
func (e *dockerEngine) remove(ctx context.Context, id string) {
	_, _ = e.client.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
}

// dockerProcess is one running login container.
type dockerProcess struct {
	engine     *dockerEngine
	id         string
	conn       io.Writer
	reader     *bufio.Reader
	closeWrite func() error
	close      func()

	once sync.Once
}

// output is the container's standard output, demultiplexed from its error stream.
func (p *dockerProcess) output() io.Reader {
	read, write := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(write, io.Discard, p.reader)
		_ = write.CloseWithError(err)
	}()
	return read
}

// stdin is the container's standard input. Closing it ends only the input side, leaving the output
// side open for the run's answer.
func (p *dockerProcess) stdin() io.WriteCloser {
	return stdin{writer: p.conn, closeWrite: p.closeWrite}
}

// stdin writes to a container's standard input and closes only that side.
type stdin struct {
	writer     io.Writer
	closeWrite func() error
}

func (s stdin) Write(b []byte) (int, error) { return s.writer.Write(b) }
func (s stdin) Close() error                { return s.closeWrite() }

// waitTimeout bounds how long a code is waited for: a run that never ends is a failed session.
const waitTimeout = 10 * time.Minute

// wait waits for the container to end and answers its exit code.
func (p *dockerProcess) wait() (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	return p.engine.wait(ctx, p.id)
}

// end removes the container and closes its streams (LOGIN-8).
func (p *dockerProcess) end() error {
	p.once.Do(func() {
		if p.close != nil {
			p.close()
		}
		p.engine.remove(context.WithoutCancel(context.Background()), p.id)
	})
	return nil
}

// The runner satisfies the daemon's login contracts.
var (
	_ daemon.LoginHarness = (*harness)(nil)
	_ daemon.LoginSignIn  = (*signIn)(nil)
)
