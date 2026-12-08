package loginrun

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/daemon"
)

// aToken is a token of the shape `claude setup-token` prints: `sk-ant-oat01-` and 95 more.
var aToken = "sk-ant-oat01-" + strings.Repeat("Ab3_-", 19)

// address is the sign-in address Claude Code 2.1.329 printed on this host.
const address = "https://claude.com/cai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e" +
	"&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=user%3Ainference" +
	"&code_challenge=duYLURXmV3OtnKesMQe47Oe3j7NnqJm6HPk_SEOAVQU&code_challenge_method=S256&state=PKyvTYiuD9Kpb-3V4PMkeqimvXyI-ww5nttv62gAriI"

// signInScreen is what `claude setup-token` 2.1.329 printed on a terminal of 1000 columns, recorded on
// this host: words apart by cursor moves, not spaces, and the address inside a hyperlink (OSC 8).
var signInScreen = "\x1b[38;5;174mWelcome\x1b[9Gto\x1b[12GClaude\x1b[19GCode\x1b[24G\x1b[38;5;246mv2.1.329\x1b[39m\r\r\n\r\r\n" +
	"\x1b[2GBrowser\x1b[10Gdidn't\x1b[17Gopen?\x1b[23GUse\x1b[27Gthe\x1b[31GURL\x1b[35Gbelow\x1b[41Gto\x1b[44Gsign\x1b[49Gin\r\r\n\r\r\n" +
	"\x1b]8;id=jf43dx;" + address + "\x07\x1b[38;5;246m" + address + "\x1b[39m\x1b]8;;\x07\r\r\n\r\r\n" +
	"\x1b[2GPaste\x1b[8Gcode\x1b[13Ghere\x1b[18Gif\x1b[21Gprompted\r\r\n"

// tokenScreen is what the harness prints once the provider takes the code: its texts, as the CLI
// 2.1.329 holds them, styled as its sign-in screen is. The token is its own line, in a colour.
func tokenScreen(token string) string {
	return "\x1b[2G\x1b[32m✔\x1b[4GLong-lived\x1b[15Gauthentication\x1b[30Gtoken\x1b[36Gcreated\x1b[39m\r\r\n" +
		"\x1b[2GYour\x1b[7GOAuth\x1b[13Gtoken\x1b[19G(valid\x1b[26Gfor\x1b[30G1\x1b[32Gyear):\r\r\n" +
		"\x1b[2G\x1b[38;5;220m" + token + "\x1b[39m\r\r\n" +
		"\x1b[2G\x1b[2mStore\x1b[8Gthis\x1b[13Gtoken\x1b[19Gsecurely.\x1b[22m\r\r\n" +
		"\x1b[2G\x1b[2mUse\x1b[6Gthis\x1b[11Gtoken\x1b[17Gby\x1b[20Gsetting:\x1b[29Gexport\x1b[36GCLAUDE_CODE_OAUTH_TOKEN=<token>\x1b[22m\r\r\n"
}

// fakeEngine records the containers a login run makes and answers canned output.
type fakeEngine struct {
	mu     sync.Mutex
	runs   []spec
	starts []spec
	procs  []*fakeProcess
	// login is the sign-in run's output; store what the store's check prints; result the
	// authenticated call's JSON and status its exit code.
	login  string
	store  string
	result string
	status int
	// verifyErr fails the authenticated call's run, as an engine past its deadline does.
	verifyErr error
}

func (e *fakeEngine) run(_ context.Context, c spec) (int, []byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs = append(e.runs, c)
	script := strings.Join(c.command, " ")
	switch {
	case strings.Contains(script, "CLAUDE_CODE_OAUTH_TOKEN"):
		if e.verifyErr != nil {
			return 0, nil, e.verifyErr
		}
		first := e.store
		if c.stdin != nil {
			first = "token " + Digest(string(c.stdin)) + "\n"
		}
		return e.status, []byte(first + e.result), nil
	case strings.Contains(script, "sha256sum"):
		return 0, []byte(e.store), nil
	}
	return 0, nil, nil
}

func (e *fakeEngine) start(_ context.Context, c spec) (process, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.starts = append(e.starts, c)
	p := &fakeProcess{out: strings.NewReader(e.login)}
	e.procs = append(e.procs, p)
	return p, nil
}

// calls labels the runs made, in order, by what each does.
func (e *fakeEngine) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	names := make([]string, 0, len(e.runs))
	for _, c := range e.runs {
		script := strings.Join(c.command, " ")
		switch {
		case strings.Contains(script, "cat >"):
			names = append(names, "write")
		case strings.Contains(script, "rm -f"):
			names = append(names, "cleanup")
		case strings.Contains(script, "CLAUDE_CODE_OAUTH_TOKEN"):
			names = append(names, "verify")
		case strings.Contains(script, "sha256sum"):
			names = append(names, "check")
		default:
			names = append(names, script)
		}
	}
	return names
}

type fakeProcess struct {
	out io.Reader
	in  bytes.Buffer
}

func (p *fakeProcess) output() io.Reader     { return p.out }
func (p *fakeProcess) stdin() io.WriteCloser { return nopWriteCloser{&p.in} }
func (p *fakeProcess) end() error            { return nil }

func testHarness(engine engine) *harness {
	return &harness{cfg: Config{
		Harness: "claude-code", Image: "claude-code@sha256:0", Store: "/var/lib/garam-bot-login",
		LoginCommand: []string{"login"}, VerifyCommand: "verify",
	}, engine: engine}
}

const (
	verified = `{"type":"result","subtype":"success","is_error":false,"result":"OK"}`
	// refused is what Claude Code 2.1.329 answered on this host for a token the provider refuses.
	refused = `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
		`"api_error_type":"authentication_error","result":"Failed to authenticate. API Error: 401 OAuth access token is invalid."}`
)

func TestHarness_SignInWritesTheTokenOnlyAfterTheProviderTakesIt(t *testing.T) {
	engine := &fakeEngine{login: signInScreen + tokenScreen(aToken), result: verified}
	h := testHarness(engine)
	run, err := h.SignIn(context.Background())
	require.NoError(t, err)
	assert.Equal(t, address, run.URL(), "the whole address, out of the terminal's styling (LOGIN-5)")

	digest, err := run.Code("the-code#the-state")
	require.NoError(t, err, "LOGIN-6")
	assert.Equal(t, Digest(aToken), digest)

	// The raw terminal submits on a carriage return; a line feed is not taken (recorded on 2.1.329).
	assert.Equal(t, "the-code#the-state\r", engine.procs[0].in.String(), "LOGIN-6")

	// The authenticated call runs before the store is written, in that order (LOGIN-4, LOGIN-7).
	assert.Equal(t, []string{"verify", "write"}, engine.calls())
	verify, write := engine.runs[0], engine.runs[1]
	// The token travels on each run's standard input, as the token itself, never in a command line
	// or the environment (LOGIN-7).
	for _, c := range []spec{verify, write} {
		assert.Equal(t, aToken, string(c.stdin))
		assert.NotContains(t, strings.Join(c.command, " "), "sk-ant-")
		assert.NotContains(t, strings.Join(c.env, " "), "sk-ant-")
		assert.True(t, c.noLog, "LOGIN-7")
	}
	assert.True(t, verify.network, "the call reaches the provider")
	assert.False(t, write.network)
	assert.Contains(t, strings.Join(write.command, " "), tokenName, "the token is written to the store")

	// The sign-in run has a terminal, the network and no log driver (LOGIN-4, LOGIN-7).
	require.Len(t, engine.starts, 1)
	assert.True(t, engine.starts[0].tty)
	assert.True(t, engine.starts[0].network)
	assert.True(t, engine.starts[0].noLog)
}

func TestHarness_SignInWithoutAnAddress(t *testing.T) {
	h := testHarness(&fakeEngine{login: "no address here\n"})
	_, err := h.SignIn(context.Background())
	assert.Error(t, err, "LOGIN-5")
}

func TestHarness_CodeRefusesWhatIsNotOneWholeToken(t *testing.T) {
	for name, screen := range map[string]string{
		// Control in the first case's shape: the same screen with a whole token is taken (below).
		"a token cut by the terminal's width": strings.Replace(tokenScreen(aToken), aToken+"\x1b[39m\r\r\n",
			aToken[:78]+"\x1b[39m\r\r\n\x1b[2G\x1b[38;5;220m"+aToken[78:]+"\x1b[39m\r\r\n", 1),
		"an API key, not a long-lived token": tokenScreen("sk-ant-api03-" + strings.Repeat("Ab3_-", 19)),
		"two tokens":                         tokenScreen(aToken) + tokenScreen("sk-ant-oat01-"+strings.Repeat("Zz9", 30)),
		"none":                               "OAuth error: That code wasn't accepted.\r\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			engine := &fakeEngine{login: signInScreen + screen, result: verified}
			run, err := testHarness(engine).SignIn(context.Background())
			require.NoError(t, err)
			_, err = run.Code("the-code")
			assert.Error(t, err, "LOGIN-4")
			assert.Empty(t, engine.calls(), "nothing is verified or written")
		})
	}
	t.Run("control: one whole token", func(t *testing.T) {
		engine := &fakeEngine{login: signInScreen + tokenScreen(aToken), result: verified}
		run, err := testHarness(engine).SignIn(context.Background())
		require.NoError(t, err)
		_, err = run.Code("the-code")
		assert.NoError(t, err)
	})
}

func TestHarness_CodeLeavesTheStoreWithoutTheProvidersYes(t *testing.T) {
	for name, engine := range map[string]*fakeEngine{
		"the provider refuses it":      {result: refused, status: 1},
		"the provider is overloaded":   {result: `{"type":"result","is_error":true,"api_error_status":529}`, status: 1},
		"the call outlasts its bound":  {verifyErr: context.DeadlineExceeded},
		"the harness prints no result": {result: "boom", status: 1},
	} {
		t.Run(name, func(t *testing.T) {
			engine.login = signInScreen + tokenScreen(aToken)
			run, err := testHarness(engine).SignIn(context.Background())
			require.NoError(t, err)
			_, err = run.Code("the-code")
			assert.Error(t, err, "LOGIN-4")
			assert.Equal(t, []string{"verify"}, engine.calls(), "the store is never written")
			assert.NotContains(t, err.Error(), "401 OAuth", "no part of the harness's output (LOGIN-7)")
		})
	}
}

func TestHarness_AnEndedSessionNeverWritesAndAWriteIsNotCancelled(t *testing.T) {
	engine := &fakeEngine{login: signInScreen + tokenScreen(aToken), result: verified}
	run, err := testHarness(engine).SignIn(context.Background())
	require.NoError(t, err)
	assert.True(t, run.End(), "LOGIN-8")
	_, err = run.Code("the-code")
	assert.Error(t, err, "a cancelled session never writes the store (LOGIN-8)")
	assert.NotContains(t, engine.calls(), "write")

	// Control: once the write has begun, an end no longer stops it.
	engine = &fakeEngine{login: signInScreen + tokenScreen(aToken), result: verified}
	run, err = testHarness(engine).SignIn(context.Background())
	require.NoError(t, err)
	_, err = run.Code("the-code")
	require.NoError(t, err)
	assert.False(t, run.End(), "the session ends as its write did (LOGIN-8)")
}

func TestHarness_CheckReadsTheStoreAloneAndVerifyAsksTheProvider(t *testing.T) {
	digest := Digest(aToken)
	for name, c := range map[string]struct {
		store string
		want  daemon.LoginFinding
	}{
		"no token":  {"none\n", daemon.LoginFinding{Token: daemon.TokenNone}},
		"malformed": {"malformed\n", daemon.LoginFinding{Token: daemon.TokenMalformed}},
		"a token":   {"token " + digest + "\n", daemon.LoginFinding{Token: daemon.TokenPresent, Digest: digest}},
		"garbage":   {"boom\n", daemon.LoginFinding{Token: daemon.TokenMalformed}},
	} {
		t.Run(name, func(t *testing.T) {
			engine := &fakeEngine{store: c.store}
			got, err := testHarness(engine).Check(context.Background())
			require.NoError(t, err)
			assert.Equal(t, c.want, got, "LOGIN-2")
			check := engine.runs[0]
			assert.False(t, check.network, "the store's check spends nothing of the account")
			require.Len(t, check.mounts, 1)
			assert.True(t, check.mounts[0].readOnly)
		})
	}

	engine := &fakeEngine{store: "token " + digest + "\n", result: refused, status: 1}
	got, err := testHarness(engine).Verify(context.Background())
	require.NoError(t, err)
	assert.Equal(t, daemon.LoginFinding{Token: daemon.TokenPresent, Digest: digest, Verdict: daemon.VerdictRefused}, got, "LOGIN-2")
	assert.True(t, engine.runs[0].network)
	assert.True(t, engine.runs[0].mounts[0].readOnly)
}

func TestVerdictOf(t *testing.T) {
	for name, c := range map[string]struct {
		code int
		out  string
		want daemon.LoginVerdict
	}{
		"an answer":               {0, verified, daemon.VerdictVerified},
		"a 401":                   {1, refused, daemon.VerdictRefused},
		"an authentication error": {1, `{"type":"result","is_error":true,"api_error_type":"authentication_error"}`, daemon.VerdictRefused},
		"a 403":                   {1, `{"type":"result","is_error":true,"api_error_status":403}`, daemon.VerdictInconclusive},
		"a permission error":      {1, `{"type":"result","is_error":true,"api_error_type":"permission_error"}`, daemon.VerdictInconclusive},
		"a rate limit":            {1, `{"type":"result","is_error":true,"api_error_status":429}`, daemon.VerdictInconclusive},
		"an error that exits 0":   {0, `{"type":"result","is_error":true}`, daemon.VerdictInconclusive},
		"an answer that fails":    {1, verified, daemon.VerdictInconclusive},
		"no JSON":                 {0, "OK", daemon.VerdictInconclusive},
		"JSON that is no result":  {0, `{"is_error":false}`, daemon.VerdictInconclusive},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.want, verdictOf(c.code, []byte("noise\n"+c.out+"\n")))
		})
	}
}

func TestTerminalText_TakesTheWholeAddressOfAWrappedLink(t *testing.T) {
	// On a terminal of 80 columns, 2.1.329 wrapped the address over lines, each a hyperlink to the
	// whole address (recorded on this host).
	line := "\x1b]8;id=lb7xp2;" + address + "\x07\x1b[38;5;246m" + address[:78] + "\x1b[39m\x1b]8;;\x07\r\r"
	links, text := terminalText(line)
	got, ok := httpsAddress(links, text)
	require.True(t, ok)
	assert.Equal(t, address, got, "LOGIN-5")
	assert.NotContains(t, text, "\x1b")

	// Without a hyperlink the text shown is read, its words apart though the terminal moved the
	// cursor between them.
	_, text = terminalText("\x1b[2GOpen\x1b[7Ghttps://login.example/a?b=1\x1b[40Gto\x1b[43Gsign")
	got, ok = httpsAddress(nil, text)
	require.True(t, ok)
	assert.Equal(t, "https://login.example/a?b=1", got)
	_, ok = httpsAddress(nil, "http://claude.ai/oauth")
	assert.False(t, ok)
}

func TestContainerSpec_PinsTheSandbox(t *testing.T) {
	config, host := containerSpec(spec{
		image: "harness@sha256:0", user: harnessUser, command: []string{"claude", "setup-token"},
		mounts: []bind{{source: "/var/lib/garam-bot-login", target: storeMount}}, network: true,
		tty: true, noLog: true,
	}, true)
	assert.Equal(t, "harness@sha256:0", config.Image)
	assert.Equal(t, harnessUser, config.User)
	assert.True(t, config.Tty, "the sign-in needs a terminal")
	assert.Equal(t, [2]uint{consoleHeight, consoleWidth}, host.ConsoleSize, "wider than anything the harness prints on a line")
	assert.True(t, config.OpenStdin)
	assert.True(t, config.StdinOnce)
	assert.Equal(t, []string{"ALL"}, host.CapDrop, "no capability (never --privileged)")
	assert.Equal(t, []string{"no-new-privileges"}, host.SecurityOpt)
	assert.False(t, host.Privileged)
	assert.Equal(t, container.NetworkMode("bridge"), host.NetworkMode)
	assert.Equal(t, container.LogConfig{Type: "none"}, host.LogConfig, "the token reaches no log driver (LOGIN-7)")
	require.Len(t, host.Mounts, 1)
	assert.False(t, host.Mounts[0].ReadOnly)

	// A run with no network and no terminal: the store's check.
	_, check := containerSpec(spec{user: harnessUser, mounts: []bind{{source: "/store", target: storeMount, readOnly: true}}}, false)
	assert.Equal(t, container.NetworkMode("none"), check.NetworkMode)
	assert.True(t, check.Mounts[0].ReadOnly)
	assert.Equal(t, [2]uint{}, check.ConsoleSize)
}
