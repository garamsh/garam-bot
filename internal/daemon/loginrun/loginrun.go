// Package loginrun runs a harness's own login and its own check in a container of the harness's image
// and writes the long-lived token the harness prints to the place's login store (ADR 0058, interface
// 12 LOGIN-2 to LOGIN-8). It is the production daemon.LoginHarness; the conformance fixture keeps a
// stand-in instead.
//
// The store holds the token as one file, mode 0600, owned by the harness image's uid 65532, and is
// mounted read-only. A Bot consumes it through CLAUDE_CODE_OAUTH_TOKEN, which its adapter injects
// into the harness process alone (LOGIN-4, LOGIN-7): the daemon never writes a credential into a
// Bot's files. The daemon keeps the code and the token in memory alone and hands them to engine runs
// that write them.
package loginrun

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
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

const (
	// storeMount is where a run sees the store.
	storeMount = "/store"
	// tokenName is the file of the store the long-lived token is written to, and the one a Bot's
	// adapter reads through CLAUDE_CODE_OAUTH_TOKEN_FILE (LOGIN-4, ADR 0058).
	tokenName = "oauth-token"
	// harnessUser is the uid the harness image runs as, and the owner of the store and its token
	// (LOGIN-4, ADR 0058).
	harnessUser = "65532:65532"
	// configDir is a writable configuration directory a check runs with: the harness writes its own
	// state under CLAUDE_CONFIG_DIR, so a check against a read-only store cannot use the store as one
	// (LOGIN-2).
	configDir = "/tmp/claude-config"
	// tokenPrefix starts the long-lived token `claude setup-token` prints.
	tokenPrefix = "sk-ant-"
)

// defaultCheckCommand is the harness's own check of its login, a shell snippet run with the token in
// CLAUDE_CODE_OAUTH_TOKEN (LOGIN-2).
const defaultCheckCommand = "claude auth status"

// defaultLoginCommand is the harness's own sign-in (LOGIN-4).
var defaultLoginCommand = []string{"claude", "setup-token"}

// Config is what a runner is given.
type Config struct {
	// Harness is the harness's name, as interface 2 names it.
	Harness string
	// Image is the harness's image, as --workspace-image names it.
	Image string
	// Store is the place's login store, --user-login-dir.
	Store string
	// EngineHost is the container engine's socket, as --container-host names it; empty, the
	// environment decides as the docker CLI's does.
	EngineHost string
	// Logger receives what a run reports; slog.Default() where nil.
	Logger *slog.Logger
	// LoginCommand is the harness's own sign-in command, `claude setup-token` where empty.
	LoginCommand []string
	// CheckCommand is the harness's own check of its login, a shell snippet, `claude auth status`
	// where empty. It runs with CLAUDE_CODE_OAUTH_TOKEN set and a writable CLAUDE_CONFIG_DIR.
	CheckCommand string
}

// New returns the production daemon.LoginHarness for cfg. It does not reach the engine.
func New(cfg Config) (daemon.LoginHarness, error) {
	if cfg.Harness == "" || cfg.Image == "" || cfg.Store == "" {
		return nil, errors.New("loginrun: a harness, an image and a store are required")
	}
	if !filepath.IsAbs(cfg.Store) {
		return nil, errors.New("loginrun: the store is an absolute path")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if len(cfg.LoginCommand) == 0 {
		cfg.LoginCommand = defaultLoginCommand
	}
	if cfg.CheckCommand == "" {
		cfg.CheckCommand = defaultCheckCommand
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

// log is the runner's logger, slog.Default() where the config named none.
func (h *harness) log() *slog.Logger {
	if h.cfg.Logger != nil {
		return h.cfg.Logger
	}
	return slog.Default()
}

// Check runs the harness's own check of its login against the store and reports what it finds
// (LOGIN-2). A run that fails, or output it cannot read, is answered unknown.
func (h *harness) Check(ctx context.Context) (state, account string, err error) {
	script := "mkdir -p " + configDir + " && export CLAUDE_CONFIG_DIR=" + configDir +
		" && export CLAUDE_CODE_OAUTH_TOKEN=\"$(cat " + storeMount + "/" + tokenName + ")\" && " + h.cfg.CheckCommand
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		mounts:  []bind{{source: h.cfg.Store, target: storeMount, readOnly: true}},
		noLog:   true,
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

// SignIn starts the harness's own login and answers the address it prints (LOGIN-4, LOGIN-5). The
// token it prints is captured by the session and written to the store only once the harness's own
// check accepts it (LOGIN-6, LOGIN-7).
func (h *harness) SignIn(ctx context.Context) (daemon.LoginSignIn, error) {
	proc, err := h.engine.start(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: h.cfg.LoginCommand,
		// A writable configuration directory, which the harness writes its own state to; the sign-in
		// needs no store mounted (LOGIN-4).
		env: []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=/tmp"},
		// `claude setup-token` is an interactive prompt: it needs a terminal, so the run has one
		// (N3, LOGIN-4).
		tty: true,
		// The harness prints the long-lived token, so nothing of its output reaches a log driver
		// (LOGIN-7, DMN-6).
		noLog: true,
	})
	if err != nil {
		return nil, err
	}
	s := &signIn{
		harness: h, proc: proc, url: make(chan string, 1), done: make(chan struct{}),
		temp: tokenName + "." + randomHex(8) + ".new",
	}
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
			s.End()
			return nil, errors.New("the harness's login ended before it printed an address")
		}
	case <-ctx.Done():
		s.End()
		return nil, ctx.Err()
	}
}

// verify runs the harness's own check with the token, against a writable configuration directory, and
// reports the account and whether the harness found the login signed in (LOGIN-2, LOGIN-4). It runs
// before the token is written, so a token the harness refuses leaves the store as it was.
func (h *harness) verify(ctx context.Context, token string) (account string, ok bool) {
	script := "mkdir -p " + configDir + " && export CLAUDE_CONFIG_DIR=" + configDir +
		" && export CLAUDE_CODE_OAUTH_TOKEN=\"$(cat)\" && " + h.cfg.CheckCommand
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		stdin:   []byte(token),
		noLog:   true,
	})
	if err != nil || code != 0 {
		return "", false
	}
	state, account := parseCheck(out)
	return account, state == v1alpha1.LoginLoggedIn
}

// writeToken writes the token to the store, mode 0600, as the harness image's uid, under a temporary
// name it then renames, so the store holds either the old token or the new one whole (LOGIN-4, N4).
// The token travels on the run's standard input, never in its command line or its environment.
func (h *harness) writeToken(ctx context.Context, temp, token string) error {
	store := storeMount + "/" + tokenName
	script := "umask 077 && cat > " + storeMount + "/" + temp + " && mv " + storeMount + "/" + temp + " " + store
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		mounts:  []bind{{source: h.cfg.Store, target: storeMount}},
		stdin:   []byte(token),
		noLog:   true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("write the login token: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// cleanup removes the temporary file a session wrote its token under, and never another session's
// (LOGIN-8, N5).
func (h *harness) cleanup(ctx context.Context, temp string) error {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", "rm -f " + storeMount + "/" + temp},
		mounts:  []bind{{source: h.cfg.Store, target: storeMount}},
		noLog:   true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remove the login token's temporary file: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// signIn is one running sign-in (LOGIN-4). It reads the address and the long-lived token the harness
// prints and hands the harness the code the person pasted once (LOGIN-5, LOGIN-6).
type signIn struct {
	harness *harness
	proc    process
	address string
	// temp is the temporary file name the token is written under, its own alone (N5).
	temp string

	url  chan string
	done chan struct{}
	once sync.Once

	mu    sync.Mutex
	token string
	// swapMu serializes End with the write, so a cancel that lands before the write leaves the store
	// as it was (LOGIN-8).
	swapMu    sync.Mutex
	cancelled bool
}

// read scans the harness's output for the first https address and the first long-lived token, and
// keeps nothing else (LOGIN-5, LOGIN-7).
func (s *signIn) read() {
	defer close(s.done)
	scanner := bufio.NewScanner(s.proc.output())
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	foundURL := false
	for scanner.Scan() {
		line := scanner.Text()
		if !foundURL {
			if address, ok := httpsAddress(line); ok {
				foundURL = true
				s.url <- address
			}
		}
		if token, ok := tokenOf(line); ok {
			s.mu.Lock()
			if s.token == "" {
				s.token = token
			}
			s.mu.Unlock()
		}
	}
}

// URL is the address the harness printed (LOGIN-5).
func (s *signIn) URL() string { return s.address }

// Code hands the harness the code and waits for the run to end (LOGIN-6). It reports the account the
// harness now names and whether the run exited 0, its token verified and the store was written. A
// session cancelled while the harness ran never writes the store (LOGIN-4, LOGIN-8).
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
	select {
	case <-s.done:
	case <-time.After(attachDrain):
	}
	if s.isCancelled() {
		return "", false
	}
	token := s.longLivedToken()
	if token == "" {
		s.harness.log().Error("the harness's login printed no long-lived token")
		return "", false
	}
	// The token is checked and only then written, so a token the harness refuses leaves the store as
	// it was (LOGIN-4, LOGIN-7).
	ctx := context.WithoutCancel(context.Background())
	account, verified := s.harness.verify(ctx, token)
	if !verified {
		s.harness.log().Error("the place's login did not verify")
		return "", false
	}
	// End and the write are serialized, so a cancel that lands before the write's critical section
	// leaves the store as it was (LOGIN-8).
	s.swapMu.Lock()
	defer s.swapMu.Unlock()
	if s.cancelled {
		return "", false
	}
	if err := s.harness.writeToken(ctx, s.temp, token); err != nil {
		s.harness.log().Error("write the place's login token", "error", err)
		return "", false
	}
	return account, true
}

// End ends the run, leaving the store as it was, and removes the run's own temporary file (LOGIN-8).
func (s *signIn) End() {
	s.swapMu.Lock()
	s.cancelled = true
	s.swapMu.Unlock()
	s.once.Do(func() {
		if s.proc != nil {
			_ = s.proc.end()
		}
		go func() { _ = s.harness.cleanup(context.WithoutCancel(context.Background()), s.temp) }()
	})
}

// isCancelled reports whether the session was cancelled.
func (s *signIn) isCancelled() bool {
	s.swapMu.Lock()
	defer s.swapMu.Unlock()
	return s.cancelled
}

// longLivedToken is the token the harness printed, empty where it printed none.
func (s *signIn) longLivedToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// attachDrain bounds how long a code waits for the run's output to end after its process does.
const attachDrain = 5 * time.Second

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

// tokenOf is the long-lived token a line holds, and whether it holds one (LOGIN-4, ADR 0058). It
// reads the token bare or after an assignment, as `export CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-…`.
func tokenOf(line string) (string, bool) {
	for _, field := range strings.Fields(line) {
		field = strings.Trim(field, `"'()[]<>,`)
		if _, value, ok := strings.Cut(field, "="); ok {
			field = strings.Trim(value, `"'()[]<>,`)
		}
		if strings.HasPrefix(field, tokenPrefix) && len(field) > len(tokenPrefix) {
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

// randomHex is n random bytes as hex, for a temporary file name.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// spec is one container a login run makes.
type spec struct {
	image   string
	user    string
	command []string
	env     []string
	mounts  []bind
	network bool
	// tty gives the run a terminal, which the harness's interactive sign-in needs (N3).
	tty bool
	// stdin is written to the container's standard input where it is not nil.
	stdin []byte
	// noLog keeps the container's output from a log driver (LOGIN-7, DMN-6).
	noLog bool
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
	id, err := e.create(ctx, c, true)
	if err != nil {
		return 0, nil, err
	}
	defer e.remove(context.WithoutCancel(ctx), id)
	// The attach is made before the start, so no output a run prints early is missed and nothing of
	// it reaches a log driver (LOGIN-5, LOGIN-7).
	attached, err := e.client.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		return 0, nil, fmt.Errorf("attach to the login run: %w", err)
	}
	defer attached.Close()
	if _, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return 0, nil, fmt.Errorf("start the login run: %w", err)
	}
	go func() {
		if len(c.stdin) > 0 {
			_, _ = attached.Conn.Write(c.stdin)
		}
		_ = attached.CloseWrite()
	}()
	out, err := readStream(c.tty, attached.Reader)
	if err != nil {
		return 0, nil, fmt.Errorf("read the login run's output: %w", err)
	}
	status, err := e.wait(ctx, id)
	return status, out, err
}

func (e *dockerEngine) start(ctx context.Context, c spec) (process, error) {
	id, err := e.create(ctx, c, true)
	if err != nil {
		return nil, err
	}
	attached, err := e.client.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		e.remove(context.WithoutCancel(ctx), id)
		return nil, fmt.Errorf("attach to the login run: %w", err)
	}
	if _, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		attached.Close()
		e.remove(context.WithoutCancel(ctx), id)
		return nil, fmt.Errorf("start the login run: %w", err)
	}
	return &dockerProcess{engine: e, id: id, conn: attached.Conn, reader: attached.Reader, tty: c.tty, closeWrite: attached.CloseWrite, close: attached.Close}, nil
}

// readStream reads a run's output: raw where the run has a terminal, demultiplexed otherwise.
func readStream(tty bool, reader io.Reader) ([]byte, error) {
	var out bytes.Buffer
	if tty {
		if _, err := io.Copy(&out, reader); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}
	// The engine multiplexes the two streams with a header on each frame.
	if _, err := stdcopy.StdCopy(&out, io.Discard, reader); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// create makes the container. A login run opens standard input and takes it once.
func (e *dockerEngine) create(ctx context.Context, c spec, stdin bool) (string, error) {
	config, host := containerSpec(c, stdin)
	created, err := e.client.ContainerCreate(ctx, client.ContainerCreateOptions{Config: config, HostConfig: host})
	if err != nil {
		return "", fmt.Errorf("make the login run: %w", err)
	}
	return created.ID, nil
}

// containerSpec is the container a login run makes: the harness image's uid, no capability, no
// privilege escalation, the least of the host mounted, and no log driver where the run prints a
// credential (LOGIN-7, DMN-6).
func containerSpec(c spec, stdin bool) (*container.Config, *container.HostConfig) {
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
		Tty:        c.tty,
		OpenStdin:  stdin,
		StdinOnce:  stdin,
		WorkingDir: "/",
	}
	host := &container.HostConfig{
		NetworkMode: mode,
		CapDrop:     []string{"ALL"},
		SecurityOpt: []string{"no-new-privileges"},
		Mounts:      mounts,
	}
	if c.noLog {
		host.LogConfig = container.LogConfig{Type: "none"}
	}
	return config, host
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
	tty        bool
	closeWrite func() error
	close      func()

	once sync.Once
}

// output is the container's standard output, streamed as it is written: raw where the container has
// a terminal, demultiplexed otherwise.
func (p *dockerProcess) output() io.Reader {
	read, write := io.Pipe()
	go func() {
		var err error
		if p.tty {
			_, err = io.Copy(write, p.reader)
		} else {
			_, err = stdcopy.StdCopy(write, io.Discard, p.reader)
		}
		_ = write.CloseWithError(err)
	}()
	return read
}

// stdin is the container's standard input. Closing it ends only the input side, leaving the output
// side open for the run's answer. A terminal's input is one stream with its output, so closing it
// early discards the answer; there the writer is left open until the run ends.
func (p *dockerProcess) stdin() io.WriteCloser {
	if p.tty {
		return nopWriteCloser{writer: p.conn}
	}
	return stdinWriter{writer: p.conn, closeWrite: p.closeWrite}
}

// stdinWriter writes to a container's standard input and closes only that side.
type stdinWriter struct {
	writer     io.Writer
	closeWrite func() error
}

func (s stdinWriter) Write(b []byte) (int, error) { return s.writer.Write(b) }
func (s stdinWriter) Close() error                { return s.closeWrite() }

// nopWriteCloser writes to a container's standard input and leaves it open.
type nopWriteCloser struct{ writer io.Writer }

func (n nopWriteCloser) Write(b []byte) (int, error) { return n.writer.Write(b) }
func (n nopWriteCloser) Close() error                { return nil }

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
