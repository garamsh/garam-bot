package loginrun

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// fakeEngine records the containers a login run makes and answers canned output.
type fakeEngine struct {
	mu     sync.Mutex
	runs   []spec
	starts []spec
	// login is the sign-in run's output, and check the check's. checkStatus is the check's exit code.
	login       string
	check       string
	checkStatus int
}

func (e *fakeEngine) run(_ context.Context, c spec) (int, []byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs = append(e.runs, c)
	if len(c.command) > 0 && c.command[0] == "check" {
		return e.checkStatus, []byte(e.check), nil
	}
	return 0, nil, nil
}

func (e *fakeEngine) start(_ context.Context, c spec) (process, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.starts = append(e.starts, c)
	return &fakeProcess{out: strings.NewReader(e.login)}, nil
}

// calls labels the runs made, in order, by what each does.
func (e *fakeEngine) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	names := make([]string, 0, len(e.runs))
	for _, c := range e.runs {
		script := strings.Join(c.command, " ")
		switch {
		case len(c.command) > 0 && c.command[0] == "check":
			names = append(names, "check")
		case strings.Contains(script, "mkdir"):
			names = append(names, "stage")
		case strings.Contains(script, "cat >"):
			names = append(names, "token")
		case strings.Contains(script, "cp -a"):
			names = append(names, "swap")
		case strings.Contains(script, "rm -rf"):
			names = append(names, "cleanup")
		default:
			names = append(names, script)
		}
	}
	return names
}

type fakeProcess struct {
	out    io.Reader
	in     io.WriteCloser
	status int
}

func (p *fakeProcess) output() io.Reader { return p.out }
func (p *fakeProcess) stdin() io.WriteCloser {
	if p.in == nil {
		p.in = nopWriteCloser{io.Discard}
	}
	return p.in
}
func (p *fakeProcess) wait() (int, error) { return p.status, nil }
func (p *fakeProcess) end() error         { return nil }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func testHarness(t *testing.T, engine engine) *harness {
	t.Helper()
	dir := t.TempDir()
	return &harness{cfg: Config{
		Harness: "claude-code", Image: "claude-code@sha256:0",
		Store: filepath.Join(dir, "store"), StateDir: filepath.Join(dir, "state"),
		LoginCommand: []string{"login"}, CheckCommand: []string{"check"},
	}, engine: engine}
}

func TestHarness_SignInFindsTheAddressWritesTheTokenAndSwapsOnSuccess(t *testing.T) {
	engine := &fakeEngine{
		login: "Open https://claude.ai/oauth/authorize?code=1 to sign in\nsk-ant-oat01-test-token\n",
		check: `{"loggedIn":true,"email":"person@example"}`,
	}
	h := testHarness(t, engine)
	run, err := h.SignIn(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://claude.ai/oauth/authorize?code=1", run.URL(), "LOGIN-5")

	account, ok := run.Code("the-code")
	require.True(t, ok, "LOGIN-6")
	assert.Equal(t, "person@example", account, "the account the check names (LOGIN-1)")

	// The staging copy, the token write, the check and the swap, in that order (LOGIN-4, LOGIN-7).
	assert.Equal(t, []string{"stage", "token", "check", "swap"}, engine.calls())

	// The staging copy runs as the harness image's uid and mounts the staging parent alone, never
	// the whole state directory (LOGIN-4).
	stage := engine.runs[0]
	assert.Equal(t, harnessUser, stage.user)
	assert.Equal(t, h.parent(), stage.mounts[0].source)
	assert.NotEqual(t, h.cfg.StateDir, stage.mounts[0].source)

	// The token travels on the write run's standard input, not its command line (LOGIN-7).
	write := engine.runs[1]
	assert.Equal(t, string(credentialsJSON("sk-ant-oat01-test-token")), string(write.stdin))
	assert.NotContains(t, strings.Join(write.command, " "), "sk-ant-")

	// The sign-in run holds no log driver, so the token reaches none (LOGIN-7, DMN-6).
	require.Len(t, engine.starts, 1)
	assert.True(t, engine.starts[0].noLog)
}

func TestHarness_SignInWithoutAnAddress(t *testing.T) {
	h := testHarness(t, &fakeEngine{login: "no address here\n"})
	_, err := h.SignIn(context.Background())
	assert.Error(t, err, "LOGIN-5")
}

func TestHarness_CodeRefusesATokenTheCheckRefuses(t *testing.T) {
	engine := &fakeEngine{
		login: "https://claude.ai/oauth/authorize\nsk-ant-oat01-test-token\n",
		check: `{"loggedIn":false}`,
	}
	h := testHarness(t, engine)
	run, err := h.SignIn(context.Background())
	require.NoError(t, err)
	_, ok := run.Code("the-code")
	assert.False(t, ok, "a token the harness refuses leaves the store as it was (LOGIN-4)")
	// The staging copy, the token write and the check ran; the swap did not.
	assert.Equal(t, []string{"stage", "token", "check"}, engine.calls())
}

func TestHarness_CodeDoesNotSwapAfterACancel(t *testing.T) {
	engine := &fakeEngine{
		login: "https://claude.ai/oauth/authorize\nsk-ant-oat01-test-token\n",
		check: `{"loggedIn":true}`,
	}
	h := testHarness(t, engine)
	run, err := h.SignIn(context.Background())
	require.NoError(t, err)
	run.End()
	_, ok := run.Code("the-code")
	assert.False(t, ok, "a cancelled session never reaches the store (LOGIN-8)")
	assert.NotContains(t, engine.calls(), "swap", "a cancelled session never swaps (LOGIN-8)")
}

func TestHarness_CheckReportsWhatTheHarnessFinds(t *testing.T) {
	for name, c := range map[string]struct {
		output string
		status int
		state  string
	}{
		"logged in": {`{"loggedIn":true,"email":"person@example"}`, 0, v1alpha1.LoginLoggedIn},
		"missing":   {`{"loggedIn":false}`, 0, v1alpha1.LoginMissing},
		"a failure": {"boom", 1, v1alpha1.LoginUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			h := testHarness(t, &fakeEngine{check: c.output, checkStatus: c.status})
			state, _, err := h.Check(context.Background())
			require.NoError(t, err)
			assert.Equal(t, c.state, state, "LOGIN-2")
		})
	}
}

func TestContainerSpec_PinsTheSandbox(t *testing.T) {
	config, host := containerSpec(spec{
		image: "harness@sha256:0", user: harnessUser, command: []string{"claude", "setup-token"},
		mounts: []bind{{source: "/state/login", target: stagingMount}}, network: true, noLog: true,
	}, true)
	assert.Equal(t, "harness@sha256:0", config.Image)
	assert.Equal(t, harnessUser, config.User)
	assert.True(t, config.OpenStdin)
	assert.True(t, config.StdinOnce)
	assert.Equal(t, []string{"ALL"}, host.CapDrop, "no capability (never --privileged)")
	assert.Equal(t, []string{"no-new-privileges"}, host.SecurityOpt)
	assert.Equal(t, container.NetworkMode("bridge"), host.NetworkMode)
	assert.Equal(t, container.LogConfig{Type: "none"}, host.LogConfig, "the token reaches no log driver (LOGIN-7)")
	require.Len(t, host.Mounts, 1)
	assert.False(t, host.Mounts[0].ReadOnly)

	// A check mounts the store read-only and needs no network (LOGIN-2).
	_, check := containerSpec(spec{user: harnessUser, mounts: []bind{{source: "/store", target: loginPath, readOnly: true}}}, false)
	assert.Equal(t, container.NetworkMode("none"), check.NetworkMode)
	assert.True(t, check.Mounts[0].ReadOnly)
	assert.NotEqual(t, container.LogConfig{Type: "none"}, check.LogConfig)
}

func TestParseCheckAndAddressAndToken(t *testing.T) {
	assert.Equal(t, v1alpha1.LoginLoggedIn, mustState(t, `{"loggedIn":true}`))
	assert.Equal(t, v1alpha1.LoginExpired, mustState(t, "your login has expired"))
	assert.Equal(t, v1alpha1.LoginMissing, mustState(t, "not logged in"))

	address, ok := httpsAddress("open 'https://claude.ai/oauth?code=1' now")
	require.True(t, ok)
	assert.Equal(t, "https://claude.ai/oauth?code=1", address)
	_, ok = httpsAddress("http://claude.ai/oauth")
	assert.False(t, ok)

	token, ok := tokenOf("export CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc")
	require.True(t, ok)
	assert.Equal(t, "sk-ant-oat01-abc", token)
	_, ok = tokenOf("no token here")
	assert.False(t, ok)
}

func mustState(t *testing.T, out string) string {
	t.Helper()
	state, _ := parseCheck([]byte(out))
	return state
}
