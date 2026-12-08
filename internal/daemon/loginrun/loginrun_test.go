package loginrun

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// fakeEngine records the containers a login run makes and answers canned output.
type fakeEngine struct {
	mu     sync.Mutex
	runs   []spec
	starts []spec
	output string
	status int
}

func (e *fakeEngine) run(_ context.Context, c spec) (int, []byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs = append(e.runs, c)
	return e.status, []byte(e.output), nil
}

func (e *fakeEngine) start(_ context.Context, c spec) (process, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.starts = append(e.starts, c)
	return &fakeProcess{out: strings.NewReader(e.output), status: e.status}, nil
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

func testHarness(engine engine) *harness {
	return &harness{cfg: Config{
		Harness: "claude-code", Image: "claude-code@sha256:0", Store: "/var/lib/garam-bot-login",
		StateDir: "/var/lib/garam-bot-daemon",
	}, engine: engine}
}

func TestHarness_SignInFindsTheAddressAndSwapsOnSuccess(t *testing.T) {
	engine := &fakeEngine{output: "Open https://claude.ai/oauth/authorize?code=1 to sign in\n"}
	h := testHarness(engine)
	run, err := h.SignIn(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://claude.ai/oauth/authorize?code=1", run.URL(), "LOGIN-5")
	require.Len(t, engine.runs, 1, "the staging copy is made by an engine run (LOGIN-4)")
	assert.Equal(t, "0:0", engine.runs[0].user, "the engine run that makes the staging copy runs as root")
	require.Len(t, engine.starts, 1)
	assert.Equal(t, harnessUser, engine.starts[0].user, "the login runs as the image's uid (ADR 0058)")
	assert.Equal(t, loginPath, engine.starts[0].mounts[0].target)

	account, ok := run.Code("the-code")
	require.True(t, ok, "LOGIN-6")
	assert.Equal(t, "", account)
	require.Len(t, engine.runs, 2, "the staging copy is swapped in on success (LOGIN-4)")
	assert.Contains(t, strings.Join(engine.runs[1].command, " "), storeMount)
}

func TestHarness_SignInWithoutAnAddress(t *testing.T) {
	h := testHarness(&fakeEngine{output: "no address here\n"})
	_, err := h.SignIn(context.Background())
	assert.Error(t, err, "LOGIN-5")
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
			h := testHarness(&fakeEngine{output: c.output, status: c.status})
			state, _, err := h.Check(context.Background())
			require.NoError(t, err)
			assert.Equal(t, c.state, state, "LOGIN-2")
		})
	}
}

func TestParseCheckAndAddress(t *testing.T) {
	assert.Equal(t, v1alpha1.LoginLoggedIn, mustState(t, `{"loggedIn":true}`))
	assert.Equal(t, v1alpha1.LoginExpired, mustState(t, "your login has expired"))
	assert.Equal(t, v1alpha1.LoginMissing, mustState(t, "not logged in"))
	address, ok := httpsAddress("open 'https://claude.ai/oauth?code=1' now")
	require.True(t, ok)
	assert.Equal(t, "https://claude.ai/oauth?code=1", address)
	_, ok = httpsAddress("http://claude.ai/oauth")
	assert.False(t, ok)
}

func mustState(t *testing.T, out string) string {
	t.Helper()
	state, _ := parseCheck([]byte(out))
	return state
}
