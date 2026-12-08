package daemon_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// fakeHarness is a harness's own login, as a test drives it (LOGIN-2, LOGIN-4).
type fakeHarness struct {
	state   string
	account string
	nextURL string
	code    string
}

func (h *fakeHarness) Harness() string { return "claude-code" }

func (h *fakeHarness) Check(context.Context) (string, string, error) {
	return h.state, h.account, nil
}

func (h *fakeHarness) SignIn(context.Context) (daemon.LoginSignIn, error) {
	address := h.nextURL
	h.nextURL = ""
	if address == "" {
		address = "https://login.example/authorize?state=test"
	}
	h.code = "the-code"
	return &fakeSignIn{harness: h, address: address}, nil
}

// fakeSignIn is one session of a fakeHarness.
type fakeSignIn struct {
	harness *fakeHarness
	address string
}

func (s *fakeSignIn) URL() string { return s.address }

func (s *fakeSignIn) Code(code string) (string, bool) {
	if code != s.harness.code {
		return "", false
	}
	s.harness.state, s.harness.account = v1alpha1.LoginLoggedIn, "person@example"
	return s.harness.account, true
}

func (s *fakeSignIn) End() {}

// loginFixture starts a place that keeps the fake harness's login.
func loginFixture(t *testing.T) (*fixture, *fakeHarness, daemon.Service) {
	t.Helper()
	f := newFixture(t)
	h := &fakeHarness{state: v1alpha1.LoginMissing}
	f.opts.LoginHarnesses = []daemon.LoginHarness{h}
	f.opts.LoginOwners = []int{1000}
	return f, h, f.start(t)
}

func TestLogins_AnswerEachAndRefuseAnUnknownHarness(t *testing.T) {
	_, _, svc := loginFixture(t)
	logins := svc.Logins()
	require.Len(t, logins, 1)
	assert.Equal(t, "claude-code", logins[0].Harness)
	assert.NotEmpty(t, logins[0].State, "LOGIN-1")
	assert.Equal(t, logins[0], mustLogin(t, svc, "claude-code"))
	_, err := svc.Login("codex")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "LOGIN-1")
	_, err = svc.StartLogin(context.Background(), "codex")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "LOGIN-1")
}

func TestLogins_SignInTakesOneCode(t *testing.T) {
	_, _, svc := loginFixture(t)
	l, err := svc.StartLogin(context.Background(), "claude-code")
	require.NoError(t, err)
	require.NotNil(t, l.Session)
	assert.Equal(t, v1alpha1.SessionWaitingForCode, l.Session.State, "LOGIN-4")
	assert.Equal(t, "https://login.example/authorize?state=test", l.Session.URL, "LOGIN-5")
	require.NotNil(t, l.Session.ExpiresAt, "LOGIN-3")

	_, err = svc.StartLogin(context.Background(), "claude-code")
	assert.ErrorIs(t, err, daemon.ErrLoginInProgress, "LOGIN-4")

	for _, bad := range []string{"", strings.Repeat("c", v1alpha1.MaxLoginCode+1), "one\ntwo"} {
		_, err = svc.AnswerLoginCode(context.Background(), "claude-code", l.Session.ID, bad)
		assert.ErrorIs(t, err, daemon.ErrInvalidRequest, "LOGIN-6")
	}
	_, err = svc.AnswerLoginCode(context.Background(), "claude-code", "00000000-0000-4000-8000-000000000000", "the-code")
	assert.ErrorIs(t, err, daemon.ErrLoginNotWaiting, "LOGIN-6")
	assert.Equal(t, v1alpha1.SessionWaitingForCode, mustLogin(t, svc, "claude-code").Session.State, "LOGIN-6")

	l, err = svc.AnswerLoginCode(context.Background(), "claude-code", l.Session.ID, "the-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionSucceeded, l.Session.State, "LOGIN-6")
	assert.Empty(t, l.Session.URL, "LOGIN-3")
	assert.Equal(t, v1alpha1.LoginLoggedIn, l.State, "LOGIN-4")
	assert.Equal(t, l.Session, mustLogin(t, svc, "claude-code").Session, "LOGIN-1")

	_, err = svc.AnswerLoginCode(context.Background(), "claude-code", l.Session.ID, "the-code")
	assert.ErrorIs(t, err, daemon.ErrLoginNotWaiting, "LOGIN-6")
}

func TestLogins_RefusedCodeFailsTheSessionAndLeavesTheLogin(t *testing.T) {
	_, _, svc := loginFixture(t)
	require.NoError(t, svc.SetLoginState("claude-code", v1alpha1.LoginExpired, ""))
	l, err := svc.StartLogin(context.Background(), "claude-code")
	require.NoError(t, err)
	l, err = svc.AnswerLoginCode(context.Background(), "claude-code", l.Session.ID, "wrong-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionFailed, l.Session.State, "LOGIN-6")
	assert.Equal(t, v1alpha1.LoginExpired, l.State, "a session that fails leaves the login (LOGIN-4)")
}

func TestLogins_SessionAnswersHTTPSAlone(t *testing.T) {
	_, h, svc := loginFixture(t)
	h.nextURL = "http://login.example/authorize"
	l, err := svc.StartLogin(context.Background(), "claude-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionFailed, l.Session.State, "LOGIN-5")
	assert.Empty(t, l.Session.URL, "LOGIN-5")
}

func TestLogins_CancelAndExpire(t *testing.T) {
	f, _, svc := loginFixture(t)
	_, err := svc.StartLogin(context.Background(), "claude-code")
	require.NoError(t, err)
	cancelled, err := svc.CancelLogin("claude-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionCancelled, cancelled.Session.State, "LOGIN-8")
	again, err := svc.CancelLogin("claude-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionCancelled, again.Session.State, "an ended session is left as it is (LOGIN-8)")

	l, err := svc.StartLogin(context.Background(), "claude-code")
	require.NoError(t, err)
	require.Equal(t, v1alpha1.SessionWaitingForCode, l.Session.State)
	f.clock.Add(v1alpha1.CodeWait)
	expired, err := svc.Login("claude-code")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.SessionExpired, expired.Session.State, "LOGIN-8")
}

func TestLogins_ReportTheAuthKind(t *testing.T) {
	_, _, svc := loginFixture(t)
	entry := putBot(t, svc, "mira", "", "Game Lead")
	assert.Equal(t, v1alpha1.AuthKindSubscription, entry.AuthKind, "OBJ-9")
	other := fmt.Sprintf(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"nova"},` +
		`"spec":{"persona":{"role":"Game Lead"},"agent":{"harness":"codex"}}}`)
	entry, _, err := svc.PutObject(v1alpha1.KindBot, "nova", []byte(other), daemon.Precondition{})
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.AuthKindAPIKey, entry.AuthKind, "OBJ-9")
}

func TestLogins_AWaitForTheLoginHoldsTheBotUnavailable(t *testing.T) {
	_, _, svc := loginFixture(t)
	entry := putBot(t, svc, "mira", "", "Game Lead")
	svc.SetHost(v1alpha1.HostRunning, "instance-1", "")
	require.NoError(t, svc.ReportAvailability("instance-1", "mira", hosting.Report{
		Available: true, Reason: hosting.ReasonAvailable, ObservedGeneration: objectOf(t, entry).Metadata.Generation,
	}))
	_, reason, _, ok := availableOf(t, getBot(t, svc, "mira"))
	require.True(t, ok)
	assert.Equal(t, "WaitingForGateway", reason, "a Bot whose login is not signed in is not available (garam-bot#1449)")

	require.NoError(t, svc.SetLoginState("claude-code", v1alpha1.LoginLoggedIn, "person@example"))
	status, reason, _, ok := availableOf(t, getBot(t, svc, "mira"))
	require.True(t, ok)
	assert.Equal(t, "True", status, "a Bot whose login is signed in reports what its host does (DMN-2)")
	assert.Equal(t, hosting.ReasonAvailable, reason)
}

func mustLogin(t *testing.T, svc daemon.Service, harness string) v1alpha1.Login {
	t.Helper()
	l, err := svc.Login(harness)
	require.NoError(t, err)
	return l
}

// availableOf is a Bot entry's Available condition, and false where it has none.
func availableOf(t *testing.T, e v1alpha1.Entry) (status, reason, message string, ok bool) {
	t.Helper()
	for _, c := range objectOf(t, e).Status.Conditions {
		if c.Type == v1alpha1.ConditionAvailable {
			return c.Status, c.Reason, c.Message, true
		}
	}
	return "", "", "", false
}
