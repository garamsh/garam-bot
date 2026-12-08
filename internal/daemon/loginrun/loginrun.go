// Package loginrun runs a harness's own login and a minimal authenticated call of the harness in a
// container of the harness's image, and writes the long-lived token the harness prints to the place's
// login store (ADR 0058, interface 12 LOGIN-2 to LOGIN-8). It is the production daemon.LoginHarness;
// the conformance fixture keeps a stand-in instead.
//
// The store holds the token as one file, mode 0600, owned by the harness image's uid 65532, and is
// mounted read-only into the owner's Bots, whose adapter reads it and sets CLAUDE_CODE_OAUTH_TOKEN in
// the harness process (LOGIN-4). The daemon keeps the code and the token in memory alone and hands them
// to engine runs on their standard input.
package loginrun

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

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
	// consoleWidth and consoleHeight size the sign-in's terminal. The harness wraps what it prints at
	// the terminal's width, and a wrapped token or address is a cut one, so the terminal is wider than
	// anything the harness prints on one line (LOGIN-4, LOGIN-5).
	consoleWidth  = 1000
	consoleHeight = 50
	// verifyTimeout bounds a verification: the harness retries a provider it cannot reach for as long
	// as it runs, so a verification that outlasts this reached no verdict (LOGIN-2).
	verifyTimeout = 2 * time.Minute
	// tokenTimeout bounds how long a session waits for the token after its code. A code the provider
	// refuses leaves the harness at a retry prompt that never ends the run.
	tokenTimeout = 2 * time.Minute
	// attachDrain bounds how long a session waits for the run's output to end after its token.
	attachDrain = 5 * time.Second
)

// tokenShape is a long-lived token as the harness itself recognises one: the Claude Code CLI's own
// scanner for an OAuth token is `sk-ant-(?:oat|ort)\d{2}-[\w-]{20,}`, and `oat` is its access token,
// which `claude setup-token` prints. Anything else is refused (LOGIN-4).
var tokenShape = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(sk-ant-oat[0-9]{2}-[A-Za-z0-9_-]{20,})(?:[^A-Za-z0-9_-]|$)`)

// tokenRest is a line that holds nothing but a token's characters: the rest of a token the terminal
// wrapped. The harness prints its token on a line of its own, and prose after it.
var tokenRest = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tokenShapeERE is tokenShape for the store's own check, which runs in the harness's image.
const tokenShapeERE = `sk-ant-oat[0-9]{2}-[A-Za-z0-9_-]{20,}`

// maxToken bounds a token: a longer run of its characters is no token the harness printed.
const maxToken = 4096

// defaultVerifyCommand is the minimal authenticated call of the harness: one turn on the cheapest
// model, no tool, no MCP server and no session kept, its answer as JSON (LOGIN-2). It runs with the
// token in CLAUDE_CODE_OAUTH_TOKEN and a writable CLAUDE_CONFIG_DIR.
const defaultVerifyCommand = "claude -p 'Reply with the single word OK.' --model haiku --output-format json --tools '' --strict-mcp-config --no-session-persistence </dev/null"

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
	// VerifyCommand is the harness's minimal authenticated call, a shell snippet, the one-turn
	// `claude -p` where empty. It runs with CLAUDE_CODE_OAUTH_TOKEN set and a writable
	// CLAUDE_CONFIG_DIR, and prints the harness's JSON result.
	VerifyCommand string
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
	if cfg.VerifyCommand == "" {
		cfg.VerifyCommand = defaultVerifyCommand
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

// harness runs one harness's own login and its authenticated call (LOGIN-2, LOGIN-4).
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

// readStore is the shell that reads the store's token into $t and prints what it holds: `none`,
// `malformed`, or `token` and the token's digest. It prints no part of the token (LOGIN-7).
const readStore = `f=` + storeMount + `/` + tokenName + `
if [ ! -e "$f" ]; then echo none; exit 0; fi
t="$(cat "$f")" || exit 3
if [ "$(printf '%s\n' "$t" | wc -l)" != 1 ] || ! printf '%s\n' "$t" | grep -Eqx '` + tokenShapeERE + `'; then echo malformed; exit 0; fi
echo "token $(printf '%s' "$t" | sha256sum | cut -d' ' -f1)"
`

// Check reads the store alone, with no network and no use of the account: whether it holds a token of
// the harness's shape, and the token's digest (LOGIN-2).
func (h *harness) Check(ctx context.Context) (daemon.LoginFinding, error) {
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", readStore},
		mounts:  []bind{{source: h.cfg.Store, target: storeMount, readOnly: true}},
		noLog:   true,
	})
	if err != nil {
		return daemon.LoginFinding{}, err
	}
	if code != 0 {
		return daemon.LoginFinding{}, fmt.Errorf("the store's check exited %d", code)
	}
	finding, _ := parseStore(out)
	return finding, nil
}

// Verify makes one minimal authenticated call of the harness with the store's token, and reports what
// the provider answered (LOGIN-2).
func (h *harness) Verify(ctx context.Context) (daemon.LoginFinding, error) {
	// readStore ends the run where the store holds no token of the harness's shape.
	return h.call(ctx, readStore+h.callScript(), nil, []bind{{source: h.cfg.Store, target: storeMount, readOnly: true}})
}

// verifyToken makes the same call with a token the session holds in memory, before the store is
// written, so a token the provider refuses never reaches the store (LOGIN-4). The token travels on the
// run's standard input.
func (h *harness) verifyToken(ctx context.Context, token string) (daemon.LoginFinding, error) {
	script := `t="$(cat)"
echo "token $(printf '%s' "$t" | sha256sum | cut -d' ' -f1)"
` + h.callScript()
	return h.call(ctx, script, []byte(token), nil)
}

// callScript runs the authenticated call with $t as the token and a configuration directory of the
// run's own.
func (h *harness) callScript() string {
	return `export CLAUDE_CODE_OAUTH_TOKEN="$t"; unset t
export HOME=/tmp CLAUDE_CONFIG_DIR=/tmp/claude-config
mkdir -p "$CLAUDE_CONFIG_DIR"
` + h.cfg.VerifyCommand + "\n"
}

// call runs a verification and reads its finding. It has the network, since the harness reaches its
// provider, no log driver, since the run holds the token, and a deadline, since the harness retries a
// provider it cannot reach for as long as it runs (LOGIN-2, LOGIN-7).
func (h *harness) call(ctx context.Context, script string, stdin []byte, mounts []bind) (daemon.LoginFinding, error) {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	code, out, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", script},
		stdin:   stdin,
		mounts:  mounts,
		network: true,
		noLog:   true,
	})
	if err != nil {
		if ctx.Err() != nil {
			// The harness reached no verdict in time, as when it cannot reach its provider.
			return daemon.LoginFinding{Token: daemon.TokenPresent, Verdict: daemon.VerdictInconclusive}, nil
		}
		return daemon.LoginFinding{}, err
	}
	finding, rest := parseStore(out)
	if finding.Token != daemon.TokenPresent {
		return finding, nil
	}
	finding.Verdict = verdictOf(code, rest)
	return finding, nil
}

// parseStore reads the first line readStore printed, and answers the rest of the output.
func parseStore(out []byte) (daemon.LoginFinding, []byte) {
	first, rest, _ := bytes.Cut(out, []byte("\n"))
	fields := strings.Fields(string(first))
	switch {
	case len(fields) == 1 && fields[0] == "none":
		return daemon.LoginFinding{Token: daemon.TokenNone}, rest
	case len(fields) == 1 && fields[0] == "malformed":
		return daemon.LoginFinding{Token: daemon.TokenMalformed}, rest
	case len(fields) == 2 && fields[0] == "token" && len(fields[1]) == sha256.Size*2:
		return daemon.LoginFinding{Token: daemon.TokenPresent, Digest: fields[1]}, rest
	}
	return daemon.LoginFinding{Token: daemon.TokenMalformed}, rest
}

// verdictOf reads the harness's JSON result. Only a run that exits 0 with a result that is no error
// verifies the token; only the provider's 401, or an authentication_error, refuses it; anything else,
// such as an overloaded or unreachable provider, is no verdict (LOGIN-2). A 403 is no verdict too: no
// live run has shown whether the provider answers a dead token or a refused model or plan with it.
func verdictOf(code int, out []byte) daemon.LoginVerdict {
	var result struct {
		Type      string `json:"type"`
		IsError   bool   `json:"is_error"`
		Status    int    `json:"api_error_status"`
		ErrorType string `json:"api_error_type"`
	}
	line := lastJSONLine(out)
	if line == nil || json.Unmarshal(line, &result) != nil || result.Type != "result" {
		return daemon.VerdictInconclusive
	}
	switch {
	case code == 0 && !result.IsError:
		return daemon.VerdictVerified
	case result.Status == 401 || result.ErrorType == "authentication_error":
		return daemon.VerdictRefused
	}
	return daemon.VerdictInconclusive
}

// lastJSONLine is the last line of out that holds a JSON object, nil where none does.
func lastJSONLine(out []byte) []byte {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if line := bytes.TrimSpace(lines[i]); bytes.HasPrefix(line, []byte("{")) {
			return line
		}
	}
	return nil
}

// Digest is a token's digest as the store's check prints it, which tells one token from another
// without being one (LOGIN-2).
func Digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SignIn starts the harness's own login and answers the address it prints (LOGIN-4, LOGIN-5). The
// token it prints is captured by the session and written to the store only once the harness's
// authenticated call verifies it (LOGIN-6, LOGIN-7).
func (h *harness) SignIn(ctx context.Context) (daemon.LoginSignIn, error) {
	proc, err := h.engine.start(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: h.cfg.LoginCommand,
		// A writable configuration directory, which the harness writes its own state to; the sign-in
		// needs no store mounted (LOGIN-4).
		env: []string{"HOME=/tmp", "CLAUDE_CONFIG_DIR=/tmp"},
		// `claude setup-token` is an interactive prompt that reads its input in raw mode: it needs a
		// terminal, wider than anything it prints on one line (LOGIN-4).
		tty: true,
		// The harness signs in with its provider.
		network: true,
		// The harness prints the long-lived token, so nothing of its output reaches a log driver
		// (LOGIN-7, DMN-6).
		noLog: true,
	})
	if err != nil {
		return nil, err
	}
	s := &signIn{
		harness: h, proc: proc, url: make(chan string, 1), done: make(chan struct{}),
		tokenSeen: make(chan struct{}),
		temp:      tokenName + "." + randomHex(8) + ".new",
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

// writeToken writes the token to the store, mode 0600, as the harness image's uid, under a temporary
// name it then renames, so the store holds either the old token or the new one whole (LOGIN-4). The
// token travels on the run's standard input, never in its command line or its environment.
func (h *harness) writeToken(ctx context.Context, temp, token string) error {
	store, staged := storeMount+"/"+tokenName, storeMount+"/"+temp
	script := "umask 077 && cat > " + staged + " && mv " + staged + " " + store + " || { rm -f " + staged + "; exit 1; }"
	code, _, err := h.engine.run(ctx, spec{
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
		return fmt.Errorf("write the login token: exit %d", code)
	}
	return nil
}

// cleanup removes the temporary file a session wrote its token under, and never another session's
// (LOGIN-8).
func (h *harness) cleanup(ctx context.Context, temp string) error {
	code, _, err := h.engine.run(ctx, spec{
		image: h.cfg.Image, user: harnessUser,
		command: []string{"/bin/sh", "-c", "rm -f " + storeMount + "/" + temp},
		mounts:  []bind{{source: h.cfg.Store, target: storeMount}},
		noLog:   true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("remove the login token's temporary file: exit %d", code)
	}
	return nil
}

// The states of a sign-in. A run leaves running once: an end cancels it, and a verified token begins
// the write, after which an end no longer stops it (LOGIN-8).
const (
	stateRunning int32 = iota
	stateCancelled
	stateWriting
)

// signIn is one running sign-in (LOGIN-4). It reads the address and the long-lived token the harness
// prints and hands the harness the code the person pasted once (LOGIN-5, LOGIN-6).
type signIn struct {
	harness *harness
	proc    process
	address string
	// temp is the temporary file name the token is written under, its own alone.
	temp string

	url       chan string
	done      chan struct{}
	tokenSeen chan struct{}
	once      sync.Once
	state     atomic.Int32

	mu sync.Mutex
	// tokens are the distinct tokens the harness printed; a session takes exactly one.
	tokens []string
	// wrapped says a token's line was followed by one of nothing but a token's characters: the
	// terminal cut the token there.
	wrapped bool
}

// read scans the harness's terminal output for the first https address and every long-lived token,
// and keeps nothing else (LOGIN-5, LOGIN-7).
func (s *signIn) read() {
	defer close(s.done)
	scanner := bufio.NewScanner(s.proc.output())
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	foundURL, afterToken := false, false
	for scanner.Scan() {
		links, text := terminalText(scanner.Text())
		if afterToken && tokenRest.MatchString(strings.TrimSpace(text)) {
			s.mu.Lock()
			s.wrapped = true
			s.mu.Unlock()
		}
		if !foundURL {
			if address, ok := httpsAddress(links, text); ok {
				foundURL = true
				s.url <- address
			}
		}
		tokens := tokensIn(text)
		afterToken = len(tokens) > 0
		for _, token := range tokens {
			s.mu.Lock()
			if !slices.Contains(s.tokens, token) {
				s.tokens = append(s.tokens, token)
				if len(s.tokens) == 1 {
					close(s.tokenSeen)
				}
			}
			s.mu.Unlock()
		}
	}
}

// URL is the address the harness printed (LOGIN-5).
func (s *signIn) URL() string { return s.address }

// Code hands the harness the code, waits for the token it prints, verifies the token with the
// harness's authenticated call and writes it to the store, answering the token's digest (LOGIN-4,
// LOGIN-6). Its error is the daemon's own text, never the harness's output (LOGIN-7). A session ended
// before its write begins never writes the store (LOGIN-8).
func (s *signIn) Code(code string) (string, error) {
	if s.state.Load() != stateRunning {
		return "", errCancelled
	}
	stdin := s.proc.stdin()
	if stdin == nil {
		return "", errors.New("the harness's login takes no code")
	}
	// The terminal is in raw mode, where a carriage return submits the line; a line feed does not.
	// The code is written once and never kept (LOGIN-6, LOGIN-7).
	if _, err := io.WriteString(stdin, code+"\r"); err != nil {
		return "", errors.New("the harness's login did not take the code")
	}
	_ = stdin.Close()
	select {
	case <-s.tokenSeen:
	case <-s.done:
	case <-time.After(tokenTimeout):
		return "", errors.New("the harness printed no token within 2 minutes of the code: the code may have been refused")
	}
	// The harness ends shortly after it prints the token; every token it printed is read by then.
	select {
	case <-s.done:
	case <-time.After(attachDrain):
	}
	token, err := s.longLivedToken()
	if err != nil {
		return "", err
	}
	if s.state.Load() != stateRunning {
		return "", errCancelled
	}
	// The token is verified and only then written, so a token the provider refuses leaves the store as
	// it was (LOGIN-4, LOGIN-7).
	ctx := context.WithoutCancel(context.Background())
	finding, err := s.harness.verifyToken(ctx, token)
	switch {
	case err != nil:
		s.harness.log().Error("verify the place's login token", "error", err)
		return "", errors.New("the token could not be verified")
	case finding.Verdict == daemon.VerdictRefused:
		return "", errors.New("the provider refused the token the harness printed")
	case finding.Verdict != daemon.VerdictVerified:
		return "", errors.New("the token could not be verified: the harness reached no verdict, as when it cannot reach its provider")
	}
	// From here a cancel no longer stops the session: it ends as the write does (LOGIN-8).
	if !s.state.CompareAndSwap(stateRunning, stateWriting) {
		return "", errCancelled
	}
	defer s.stop(false)
	if err := s.harness.writeToken(ctx, s.temp, token); err != nil {
		s.harness.log().Error("write the place's login token", "error", err)
		return "", errors.New("the token could not be written to the store")
	}
	return Digest(token), nil
}

// errCancelled is a session's error after its end.
var errCancelled = errors.New("the session was ended")

// End ends the run and answers true, leaving the store as it was, unless the run has begun writing
// the store: then it answers false, and the session ends as the write does (LOGIN-8).
func (s *signIn) End() bool {
	if s.state.CompareAndSwap(stateRunning, stateCancelled) || s.state.Load() == stateCancelled {
		s.stop(true)
		return true
	}
	return false
}

// stop ends the run's container once, and removes the run's own temporary file where the write is not
// the one that owns it.
func (s *signIn) stop(cleanup bool) {
	s.once.Do(func() {
		if s.proc != nil {
			_ = s.proc.end()
		}
		if cleanup {
			go func() { _ = s.harness.cleanup(context.WithoutCancel(context.Background()), s.temp) }()
		}
	})
}

// longLivedToken is the one token the harness printed. A run that printed none, or more than one,
// gives the session none (LOGIN-4).
func (s *signIn) longLivedToken() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wrapped {
		return "", errors.New("the terminal cut the token the harness printed")
	}
	switch len(s.tokens) {
	case 0:
		return "", errors.New("the harness's login printed no token")
	case 1:
		return s.tokens[0], nil
	}
	return "", errors.New("the harness's login printed more than one token")
}

// The escape sequences of a terminal's output: OSC, ended by BEL or ST, whose hyperlink (OSC 8)
// carries its target; CSI, which moves the cursor between the words a line shows or styles them; and
// the two-byte rest.
var (
	oscSequence = regexp.MustCompile("\x1b\\]([^\x07\x1b]*)(?:\x07|\x1b\\\\)")
	csiSequence = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	escSequence = regexp.MustCompile("\x1b[ -/]*[0-~]")
	controls    = regexp.MustCompile("[\x00-\x08\x0b-\x1f\x7f]")
)

// terminalText is the hyperlink targets a line of terminal output carries and the text it shows,
// with every escape sequence taken out. A CSI is read as a space: the harness moves the cursor between
// words rather than printing a space.
func terminalText(line string) (links []string, text string) {
	text = oscSequence.ReplaceAllStringFunc(line, func(seq string) string {
		// A hyperlink is `8;<params>;<target>`, and one with no target ends a link.
		if hyperlink, ok := strings.CutPrefix(oscSequence.FindStringSubmatch(seq)[1], "8;"); ok {
			if _, target, ok := strings.Cut(hyperlink, ";"); ok && target != "" {
				links = append(links, target)
			}
		}
		return ""
	})
	text = csiSequence.ReplaceAllString(text, " ")
	text = escSequence.ReplaceAllString(text, "")
	text = controls.ReplaceAllString(text, " ")
	return links, text
}

// httpsAddress is the address a line shows, and whether it shows one (LOGIN-5). A hyperlink's target
// is taken first: it is the whole address where the text the line shows is cut by the terminal.
func httpsAddress(links []string, text string) (string, bool) {
	for _, link := range links {
		if strings.HasPrefix(link, "https://") {
			return link, true
		}
	}
	for _, field := range strings.Fields(text) {
		field = strings.Trim(field, `"'()[]<>,`)
		if strings.HasPrefix(field, "https://") {
			return field, true
		}
	}
	return "", false
}

// tokensIn is the long-lived tokens a line's text holds, each whole and of the harness's shape
// (LOGIN-4).
func tokensIn(text string) []string {
	var tokens []string
	for _, match := range tokenShape.FindAllStringSubmatch(text, -1) {
		if len(match[1]) <= maxToken {
			tokens = append(tokens, match[1])
		}
	}
	return tokens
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
	// tty gives the run a terminal of consoleWidth columns, which the harness's interactive sign-in
	// needs.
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
	end() error
}

// engine makes and runs the one-off containers a login needs. The daemon injects the container
// engine's own; a test injects a stand-in.
type engine interface {
	// run runs one container to completion and answers its exit code and its standard output. It
	// removes the container when ctx ends.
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
	// A run past its deadline is removed, which ends its streams: a harness that never ends holds no
	// reader here.
	stop := context.AfterFunc(ctx, func() { e.remove(context.WithoutCancel(ctx), id) })
	defer stop()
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
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}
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
	if c.tty {
		// The size given at create is set again on the started run, for an engine that sizes a
		// terminal only once it runs. A terminal neither sizes stays narrow, and a token it cuts
		// fails the session (LOGIN-4).
		_, _ = e.client.ContainerResize(ctx, id, client.ContainerResizeOptions{Height: consoleHeight, Width: consoleWidth})
	}
	return &dockerProcess{engine: e, id: id, conn: attached.Conn, reader: attached.Reader, tty: c.tty, closeWrite: attached.CloseWrite, close: attached.Close}, nil
}

// readStream reads a run's standard output: raw where the run has a terminal, demultiplexed otherwise.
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
// privilege escalation, the least of the host mounted, and no log driver where the run holds a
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
	if c.tty {
		host.ConsoleSize = [2]uint{consoleHeight, consoleWidth}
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
