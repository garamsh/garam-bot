// Package loginrun runs a harness's own login and its own check in a container of the harness's image,
// against a staging copy of the place's login store, and swaps the copy in only when the run exits 0
// and its own check signs it in (ADR 0058, interface 12 LOGIN-2 to LOGIN-8). It is the production
// daemon.LoginHarness; the conformance fixture keeps a stand-in instead.
//
// The daemon keeps the code and the printed token in memory alone and hands them to engine runs that
// write them (LOGIN-7). The store is a folder of the engine's host, owned by the harness image's uid
// 65532, so the daemon's account reaches it only through these runs, and each run touches the least
// of the host it needs.
package loginrun

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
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
	// loginPath is where a login run sees the store, and what the harness reads as CLAUDE_CONFIG_DIR.
	// It is the same target a workspace mounts the store at (containerworkspace.LoginPath).
	loginPath = "/claude-login"
	// stagingMount is where a staging run sees the dedicated folder the staging copy lives under.
	stagingMount = "/staging"
	// storeMount is where a staging run sees the store.
	storeMount = "/store"
	// stagingName is the staging copy's folder under loginDirName.
	stagingName = "staging"
	// loginDirName is the dedicated folder of the daemon's state directory the staging copy lives
	// under, so the whole state directory is never mounted into a run (LOGIN-4).
	loginDirName = "login"
	// stagingParentMode lets the harness image's uid make the staging copy under the daemon's state
	// directory, which the daemon's own account alone owns (LOGIN-4).
	stagingParentMode = 0o733
	// harnessUser is the uid the harness image runs as, and the owner of the store and its staging
	// copy (LOGIN-4, ADR 0058).
	harnessUser = "65532:65532"
	// credentialsName is the file the harness reads its login from in its config directory.
	credentialsName = ".credentials.json"
	// tokenPrefix starts the long-lived token `claude setup-token` prints.
	tokenPrefix = "sk-ant-"
)

// The harness's own commands, where Config names none (LOGIN-2, LOGIN-4).
var (
	defaultLoginCommand = []string{"claude", "setup-token"}
	defaultCheckCommand = []string{"claude", "auth", "status"}
)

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
	// LoginCommand is the harness's own sign-in command, `claude setup-token` where empty.
	LoginCommand []string
	// CheckCommand is the harness's own check of its login, `claude auth status` where empty.
	CheckCommand []string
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
	if len(cfg.LoginCommand) == 0 {
		cfg.LoginCommand = defaultLoginCommand
	}
	if len(cfg.CheckCommand) == 0 {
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

// parent is the dedicated folder of the daemon's state directory the staging copy lives under, so a
// run never mounts the whole state directory (LOGIN-4).
func (h *harness) parent() string { return filepath.Join(h.cfg.StateDir, loginDirName) }

// staging is the staging copy's host path.
func (h *harness) staging() string { return filepath.Join(h.parent(), stagingName) }

// prepare makes the staging copy's parent writable by the harness image's uid, so an engine run as
// that uid can make the staging copy under the daemon's state directory (LOGIN-4).
func (h *harness) prepare() error {
	if err := os.MkdirAll(h.parent(), 0o700); err != nil {
		return fmt.Errorf("make the login staging folder: %w", err)
	}
	if err := os.Chmod(h.parent(), stagingParentMode); err != nil {
		return fmt.Errorf("open the login staging folder: %w", err)
	}
	return nil
}

// Check runs the harness's own check of its login and reports what it finds (LOGIN-2). A run that
// fails, or output it cannot read, is answered unknown. The check needs no network.
func (h *harness) Check(ctx context.Context) (state, account string, err error) {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: h.cfg.CheckCommand,
		env:     []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=" + loginPath},
		mounts:  []bind{{source: h.cfg.Store, target: loginPath, readOnly: true}},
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
	if err := h.prepare(); err != nil {
		return nil, err
	}
	if err := h.stage(ctx); err != nil {
		return nil, err
	}
	proc, err := h.engine.start(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: h.cfg.LoginCommand,
		env:     []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=" + loginPath},
		mounts:  []bind{{source: h.staging(), target: loginPath}},
		network: true,
		// The harness prints the long-lived token, so nothing of its output reaches a log driver
		// (LOGIN-7, DMN-6).
		noLog: true,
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
			s.End()
			return nil, errors.New("the harness's login ended before it printed an address")
		}
	case <-ctx.Done():
		s.End()
		return nil, ctx.Err()
	}
}

// stage makes the staging copy with an engine run as the harness image's uid: the daemon's account
// cannot write a folder owned by that uid, so the engine makes it and copies the store into it
// (LOGIN-4, ADR 0058). The run mounts the staging copy's parent alone, never the whole state
// directory.
func (h *harness) stage(ctx context.Context) error {
	staging := stagingMount + "/" + stagingName
	script := "rm -rf " + staging + " && mkdir -m 0700 " + staging +
		" && chown " + harnessUser + " " + staging + " && cp -a " + storeMount + "/. " + staging + "/"
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		mounts: []bind{
			{source: h.parent(), target: stagingMount},
			{source: h.cfg.Store, target: storeMount, readOnly: true},
		},
		noLog: true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("stage the login store: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// writeToken writes the long-lived token the harness printed into the staging copy, as the harness's
// own credentials file, mode 0600, with an engine run (LOGIN-4, LOGIN-7, ADR 0058). The token travels
// on the run's standard input, never in its command line or its environment, and the file is replaced
// atomically.
func (h *harness) writeToken(ctx context.Context, token string) error {
	path := stagingMount + "/" + stagingName + "/" + credentialsName
	script := "umask 077 && cat > " + path + ".new && mv " + path + ".new " + path
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		mounts:  []bind{{source: h.parent(), target: stagingMount}},
		stdin:   credentialsJSON(token),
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

// verify runs the harness's own check against the staging copy and reports the account and whether
// the harness found the login signed in (LOGIN-2, LOGIN-4). It runs before the copy is swapped, so a
// token the harness refuses leaves the store as it was.
func (h *harness) verify(ctx context.Context) (account string, ok bool) {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: h.cfg.CheckCommand,
		env:     []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=" + loginPath},
		mounts:  []bind{{source: h.staging(), target: loginPath, readOnly: true}},
	})
	if err != nil || code != 0 {
		return "", false
	}
	state, account := parseCheck(out)
	return account, state == v1alpha1.LoginLoggedIn
}

// swap replaces the store with the staging copy, with an engine run as the harness image's uid, and
// removes the staging copy. Only a session whose run and check both succeeded reaches it (LOGIN-4).
func (h *harness) swap(ctx context.Context) error {
	staging := stagingMount + "/" + stagingName
	store := storeMount + "/" + credentialsName
	// The credentials file is written into the store atomically, so a copy that fails midway never
	// leaves half a credential (LOGIN-4).
	script := "cp -a " + staging + "/. " + storeMount + "/ && cp -p " + staging + "/" + credentialsName +
		" " + store + ".new && mv " + store + ".new " + store + " && rm -rf " + staging
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		mounts: []bind{
			{source: h.parent(), target: stagingMount},
			{source: h.cfg.Store, target: storeMount},
		},
		noLog: true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("swap the login store: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// cleanup removes a staging copy a session left behind, so a copy of the credential does not stay in
// the state directory (LOGIN-8).
func (h *harness) cleanup(ctx context.Context) error {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", "rm -rf " + stagingMount + "/" + stagingName},
		mounts:  []bind{{source: h.parent(), target: stagingMount}},
		noLog:   true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remove the login staging copy: exit %d: %s", code, oneLine(out))
	}
	return nil
}

// signIn is one running sign-in (LOGIN-4). It reads the address and the long-lived token the harness
// prints and hands the harness the code the person pasted once (LOGIN-5, LOGIN-6).
type signIn struct {
	harness *harness
	proc    process
	address string

	url  chan string
	done chan struct{}
	once sync.Once

	mu    sync.Mutex
	token string
	// swapMu serializes End with the swap, so a cancel that lands before the swap's critical section
	// leaves the store as it was (LOGIN-8).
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
// harness now names and whether the run exited 0, its token verified and the staging copy was swapped
// into the store. A session cancelled while the harness ran never reaches the store (LOGIN-4,
// LOGIN-8).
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
	// The token is written and checked against the staging copy, and only then swapped in, so a
	// token the harness refuses leaves the store as it was (LOGIN-4, LOGIN-7).
	ctx := context.WithoutCancel(context.Background())
	if err := s.harness.writeToken(ctx, token); err != nil {
		s.harness.log().Error("write the place's login token", "error", err)
		return "", false
	}
	account, verified := s.harness.verify(ctx)
	if !verified {
		s.harness.log().Error("the place's login did not verify")
		return "", false
	}
	// End and the swap are serialized, so a cancel that lands before the swap's critical section
	// leaves the store as it was (LOGIN-8).
	s.swapMu.Lock()
	defer s.swapMu.Unlock()
	if s.cancelled {
		return "", false
	}
	if err := s.harness.swap(ctx); err != nil {
		s.harness.log().Error("swap the place's login store", "error", err)
		return "", false
	}
	return account, true
}

// End ends the run, leaving the store as it was, and removes the staging copy (LOGIN-8).
func (s *signIn) End() {
	s.swapMu.Lock()
	s.cancelled = true
	s.swapMu.Unlock()
	s.once.Do(func() {
		if s.proc != nil {
			_ = s.proc.end()
		}
		go func() { _ = s.harness.cleanup(context.WithoutCancel(context.Background())) }()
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

// credentials is the JSON the harness keeps its login in, in its config directory.
type credentials struct {
	ClaudeAIOAuth struct {
		AccessToken string `json:"accessToken"`
	} `json:"claudeAiOauth"`
}

// credentialsJSON is the credentials file the token is written as (LOGIN-4, ADR 0058).
func credentialsJSON(token string) []byte {
	var c credentials
	c.ClaudeAIOAuth.AccessToken = token
	data, err := json.Marshal(c)
	if err != nil {
		// A struct of strings always encodes.
		panic(err)
	}
	return data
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
	id, err := e.create(ctx, c, c.stdin != nil)
	if err != nil {
		return 0, nil, err
	}
	defer e.remove(context.WithoutCancel(ctx), id)
	if _, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return 0, nil, fmt.Errorf("start the login run: %w", err)
	}
	if c.stdin != nil {
		return e.answer(ctx, id, c.stdin)
	}
	status, err := e.wait(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	if c.noLog {
		return status, nil, nil
	}
	logs, err := e.client.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return status, nil, fmt.Errorf("read the login run's output: %w", err)
	}
	defer logs.Close()
	// The engine multiplexes the two streams with a header on each frame; the check's answer is on
	// the standard output alone.
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, io.Discard, logs); err != nil {
		return status, nil, fmt.Errorf("read the login run's output: %w", err)
	}
	return status, out.Bytes(), nil
}

// answer writes stdin to a started container and reads its output whole.
func (e *dockerEngine) answer(ctx context.Context, id string, stdin []byte) (int, []byte, error) {
	attached, err := e.client.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: true, Stdout: true, Stderr: true})
	if err != nil {
		return 0, nil, fmt.Errorf("attach to the login run: %w", err)
	}
	defer attached.Close()
	go func() {
		_, _ = attached.Conn.Write(stdin)
		_ = attached.CloseWrite()
	}()
	var out bytes.Buffer
	_, _ = stdcopy.StdCopy(&out, io.Discard, attached.Reader)
	status, err := e.wait(ctx, id)
	return status, out.Bytes(), err
}

func (e *dockerEngine) start(ctx context.Context, c spec) (process, error) {
	id, err := e.create(ctx, c, true)
	if err != nil {
		return nil, err
	}
	// The attach is made before the start and replays no logs, so no address the harness prints
	// early is missed and nothing of its output reaches a log driver (LOGIN-5, LOGIN-7).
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
	return &dockerProcess{engine: e, id: id, conn: attached.Conn, reader: attached.Reader, closeWrite: attached.CloseWrite, close: attached.Close}, nil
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
	return stdinWriter{writer: p.conn, closeWrite: p.closeWrite}
}

// stdinWriter writes to a container's standard input and closes only that side.
type stdinWriter struct {
	writer     io.Writer
	closeWrite func() error
}

func (s stdinWriter) Write(b []byte) (int, error) { return s.writer.Write(b) }
func (s stdinWriter) Close() error                { return s.closeWrite() }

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
