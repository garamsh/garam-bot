//go:build conformance

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// since040 skips a test of release 0.4.0 against a daemon that serves an earlier one, and one against
// a daemon that keeps no login at all, and runs it with the first harness the place keeps a login for.
func since040(test func(t *testing.T, harness string)) func(*testing.T) {
	return func(t *testing.T) {
		var versions v1alpha1.Versions
		do(t, socket, http.MethodGet, v1alpha1.VersionsPath, nil).unmarshal(t, &versions)
		for _, v := range versions.Versions {
			if v.Version == v1alpha1.Version && !atLeast(v.SpecRelease, 4) {
				t.Skipf("the daemon serves %s %s, before 0.4.0", v.Version, v.SpecRelease)
			}
		}
		logins := loginList(t)
		if len(logins) == 0 {
			t.Skip("the place keeps no login")
		}
		harness := logins[0].Harness
		t.Cleanup(func() { api(t, http.MethodDelete, "/logins/"+harness+"/session", nil) })
		test(t, harness)
	}
}

// atLeast says whether release is 0.minor or later.
func atLeast(release string, minor int) bool {
	var major, got, patch int
	n, _ := fmt.Sscanf(release, "%d.%d.%d", &major, &got, &patch)
	return n == 3 && (major > 0 || got >= minor)
}

func loginList(t *testing.T) []v1alpha1.Login {
	t.Helper()
	got := api(t, http.MethodGet, "/logins", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var list v1alpha1.List[v1alpha1.Login]
	got.unmarshal(t, &list)
	return list.Items
}

func loginOf(t *testing.T, harness string) v1alpha1.Login {
	t.Helper()
	got := api(t, http.MethodGet, "/logins/"+harness, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var l v1alpha1.Login
	got.unmarshal(t, &l)
	return l
}

// startSession starts a session of harness, after ending one a test before it left running.
func startSession(t *testing.T, harness string) v1alpha1.LoginSession {
	t.Helper()
	api(t, http.MethodDelete, "/logins/"+harness+"/session", nil)
	got := api(t, http.MethodPost, "/logins/"+harness+"/session", nil)
	require.Equal(t, http.StatusCreated, got.status, got.raw)
	var l v1alpha1.Login
	got.unmarshal(t, &l)
	require.NotNil(t, l.Session, "a start answers the login with its session (LOGIN-4): %s", got.raw)
	return *l.Session
}

// sendCode answers harness's session id with code.
func sendCode(t *testing.T, harness, id, code string) answer {
	t.Helper()
	body, err := json.Marshal(v1alpha1.LoginCode{ID: id, Code: code})
	require.NoError(t, err)
	return api(t, http.MethodPost, "/logins/"+harness+"/session/code", body)
}

// fixtureCode is the code the harness's login takes for its session waiting for one.
func fixtureCode(t *testing.T, harness string) string {
	t.Helper()
	var answer struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(run(t, "login", "code", harness), &answer))
	require.NotEmpty(t, answer.Code)
	return answer.Code
}

// sessionOf is the session an answer's login carries.
func sessionOf(t *testing.T, a answer) v1alpha1.LoginSession {
	t.Helper()
	var l v1alpha1.Login
	a.unmarshal(t, &l)
	require.NotNil(t, l.Session, a.raw)
	return *l.Session
}

func loginsAnswerEach(t *testing.T, _ string) {
	logins := loginList(t)
	assert.True(t, slices.IsSortedFunc(logins, func(a, b v1alpha1.Login) int { return strings.Compare(a.Harness, b.Harness) }), "sorted by harness (LOGIN-1)")
	for _, l := range logins {
		assert.Equal(t, l, loginOf(t, l.Harness), "LOGIN-1")
		assert.NotEmpty(t, l.State, "LOGIN-1")
	}
	assert.Equal(t, logins, stateOf(t).Logins, "the state holds every login (WATCH-1)")
	missing := api(t, http.MethodGet, "/logins/no-such-harness", nil)
	assert.Equal(t, http.StatusNotFound, missing.status, missing.raw)
	assert.Equal(t, v1alpha1.ErrNotFound, missing.code, "LOGIN-1")
	noSession := api(t, http.MethodPost, "/logins/no-such-harness/session", nil)
	assert.Equal(t, v1alpha1.ErrNotFound, noSession.code, "LOGIN-1")
}

func loginsReportTheCheck(t *testing.T, harness string) {
	run(t, "login", "check", harness, v1alpha1.LoginLoggedIn)
	for _, state := range []string{v1alpha1.LoginExpired, v1alpha1.LoginMissing, v1alpha1.LoginUnknown, v1alpha1.LoginLoggedIn} {
		cursor := stateOf(t).Cursor
		run(t, "login", "check", harness, state)
		l := loginOf(t, harness)
		assert.Equal(t, state, l.State, "the login is what its check found (LOGIN-2)")
		assert.NotNil(t, l.CheckedAt, "LOGIN-2")
		if state != v1alpha1.LoginLoggedIn {
			assert.Empty(t, l.Account, "an account is named only while logged in (LOGIN-1)")
		}
		c, got := changes(t, cursor, 0)
		require.Equal(t, http.StatusOK, got.status, got.raw)
		change, count := changeOf(c, v1alpha1.ChangeLogin, harness)
		require.Equal(t, 1, count, "a check that changes the login is a login change (LOGIN-2, WATCH-2): %s", got.raw)
		var value v1alpha1.Login
		require.NoError(t, json.Unmarshal(change.Value, &value))
		assert.Equal(t, state, value.State, "WATCH-2")
	}
}

func loginsSessionSignsIn(t *testing.T, harness string) {
	run(t, "login", "check", harness, v1alpha1.LoginMissing)
	session := startSession(t, harness)
	assert.Regexp(t, uuid, session.ID, "LOGIN-3")
	require.Equal(t, v1alpha1.SessionWaitingForCode, session.State, "a start is answered once the session waits for a code (LOGIN-4)")
	u, err := url.Parse(session.URL)
	require.NoError(t, err)
	assert.Equal(t, "https", u.Scheme, "LOGIN-5")
	require.NotNil(t, session.ExpiresAt, "LOGIN-3")
	assert.Equal(t, v1alpha1.LoginMissing, loginOf(t, harness).State, "a session leaves the login until it succeeds (LOGIN-4)")
	got := sendCode(t, harness, session.ID, fixtureCode(t, harness))
	require.Equal(t, http.StatusOK, got.status, got.raw)
	ended := sessionOf(t, got)
	assert.Equal(t, v1alpha1.SessionSucceeded, ended.State, "a code is answered once the session ends (LOGIN-6)")
	assert.Empty(t, ended.URL, "a url only while waiting for a code (LOGIN-3)")
	l := loginOf(t, harness)
	assert.Equal(t, v1alpha1.LoginLoggedIn, l.State, "a session that succeeds logs the place in (LOGIN-4)")
	assert.Equal(t, ended, *l.Session, "a login carries its latest session (LOGIN-1)")
}

func loginsRefuseASecondSession(t *testing.T, harness string) {
	first := startSession(t, harness)
	second := api(t, http.MethodPost, "/logins/"+harness+"/session", nil)
	assert.Equal(t, http.StatusConflict, second.status, second.raw)
	assert.Equal(t, v1alpha1.ErrLoginInProgress, second.code, "LOGIN-4")
	assert.Equal(t, first, *loginOf(t, harness).Session, "a refused start leaves the session as it is (LOGIN-4)")
	cancelled := api(t, http.MethodDelete, "/logins/"+harness+"/session", nil)
	require.Equal(t, http.StatusOK, cancelled.status, cancelled.raw)
	assert.Equal(t, v1alpha1.SessionCancelled, sessionOf(t, cancelled).State, "LOGIN-8")
	again := api(t, http.MethodDelete, "/logins/"+harness+"/session", nil)
	require.Equal(t, http.StatusOK, again.status, again.raw)
	assert.Equal(t, v1alpha1.SessionCancelled, sessionOf(t, again).State, "an ended session is left as it is (LOGIN-8)")
	late := sendCode(t, harness, first.ID, "a-code")
	assert.Equal(t, v1alpha1.ErrLoginNotWaiting, late.code, "a cancelled session takes no code (LOGIN-6)")
	// Control: once the session ended, a start is taken.
	started := api(t, http.MethodPost, "/logins/"+harness+"/session", nil)
	require.Equal(t, http.StatusCreated, started.status, started.raw)
	assert.NotEqual(t, first.ID, sessionOf(t, started).ID, "LOGIN-3")
}

func loginsTakeOneCode(t *testing.T, harness string) {
	session := startSession(t, harness)
	for label, code := range map[string]string{
		"an empty code":  "",
		"a code of 1025": strings.Repeat("c", v1alpha1.MaxLoginCode+1),
		"two lines":      "one\ntwo",
	} {
		got := sendCode(t, harness, session.ID, code)
		assert.Equal(t, http.StatusBadRequest, got.status, "%s: %s", label, got.raw)
		assert.Equal(t, v1alpha1.ErrInvalidRequest, got.code, "%s (LOGIN-6)", label)
	}
	stale := sendCode(t, harness, "00000000-0000-4000-8000-000000000000", "a-code")
	assert.Equal(t, http.StatusConflict, stale.status, stale.raw)
	assert.Equal(t, v1alpha1.ErrLoginNotWaiting, stale.code, "a code names the current session (LOGIN-6)")
	assert.Equal(t, v1alpha1.SessionWaitingForCode, loginOf(t, harness).Session.State, "a refused code leaves the session waiting (LOGIN-6)")
	code := fixtureCode(t, harness)
	// Control: the code of the current session is taken, once.
	got := sendCode(t, harness, session.ID, code)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, v1alpha1.SessionSucceeded, sessionOf(t, got).State, "LOGIN-6")
	repeated := sendCode(t, harness, session.ID, code)
	assert.Equal(t, http.StatusConflict, repeated.status, repeated.raw)
	assert.Equal(t, v1alpha1.ErrLoginNotWaiting, repeated.code, "a session takes one code (LOGIN-6)")
}

func loginsRefusedCodeFails(t *testing.T, harness string) {
	run(t, "login", "check", harness, v1alpha1.LoginExpired)
	session := startSession(t, harness)
	right := fixtureCode(t, harness)
	got := sendCode(t, harness, session.ID, right+"-wrong")
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, v1alpha1.SessionFailed, sessionOf(t, got).State, "a code the harness refuses fails the session (LOGIN-6)")
	assert.Equal(t, v1alpha1.LoginExpired, loginOf(t, harness).State, "a session that fails leaves the login as it was (LOGIN-4)")
	retry := sendCode(t, harness, session.ID, right)
	assert.Equal(t, v1alpha1.ErrLoginNotWaiting, retry.code, "a failed session takes no second code (LOGIN-6)")
	// Control: a new session takes the right code.
	again := startSession(t, harness)
	got = sendCode(t, harness, again.ID, fixtureCode(t, harness))
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Equal(t, v1alpha1.SessionSucceeded, sessionOf(t, got).State)
	assert.Equal(t, v1alpha1.LoginLoggedIn, loginOf(t, harness).State)
}

func loginsNeverAnswerTheCode(t *testing.T, harness string) {
	cursor := stateOf(t).Cursor
	session := startSession(t, harness)
	code := fixtureCode(t, harness)
	require.Equal(t, http.StatusOK, sendCode(t, harness, session.ID, code).status)
	for _, path := range []string{"/logins", "/logins/" + harness, "/state", "/changes?wait=0&after=" + cursor} {
		got := api(t, http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, got.status, got.raw)
		assert.Contains(t, got.raw, session.ID, path)
		assert.NotContains(t, got.raw, code, "no answer carries a code (LOGIN-7): %s", path)
	}
}

func loginsAnswerHTTPSAlone(t *testing.T, harness string) {
	for _, address := range []string{"http://login.example/authorize?state=1", "file:///etc/passwd", "https:///no-host", "https://login.example/" + strings.Repeat("a", v1alpha1.MaxLoginURL)} {
		run(t, "login", "url", harness, address)
		session := startSession(t, harness)
		assert.Equal(t, v1alpha1.SessionFailed, session.State, "a session whose harness printed %.40s fails (LOGIN-5)", address)
		assert.Empty(t, session.URL, "LOGIN-5")
	}
	// Control: an https address is answered as the harness printed it.
	const address = "https://login.example/authorize?code=true&state=conformance"
	run(t, "login", "url", harness, address)
	session := startSession(t, harness)
	assert.Equal(t, v1alpha1.SessionWaitingForCode, session.State, "LOGIN-5")
	assert.Equal(t, address, session.URL, "LOGIN-5")
}

func loginsRestartDropsTheSession(t *testing.T, harness string) {
	run(t, "login", "check", harness, v1alpha1.LoginLoggedIn)
	session := startSession(t, harness)
	run(t, "restart")
	l := loginOf(t, harness)
	assert.Nil(t, l.Session, "a restart drops every session (LOGIN-9)")
	assert.Equal(t, v1alpha1.LoginLoggedIn, l.State, "the login outlives a restart (LOGIN-9)")
	late := sendCode(t, harness, session.ID, "a-code")
	assert.Equal(t, v1alpha1.ErrLoginNotWaiting, late.code, "LOGIN-9")
	none := api(t, http.MethodDelete, "/logins/"+harness+"/session", nil)
	assert.Equal(t, http.StatusNotFound, none.status, "a login with no session has none to cancel (LOGIN-8): %s", none.raw)
	// Control: a session starts after the restart.
	assert.Equal(t, v1alpha1.SessionWaitingForCode, startSession(t, harness).State)
}

// loginsAreTheOwnersAlone holds T-5: the place names the uids its login is for, and an admitted peer
// that is not one of them reaches no login route and sees no login in its state or its watch, while
// an owner uid does. The controller socket names a uid other than the daemon's own account, so the
// daemon's account is the peer that is refused: a login does not key on the account the daemon runs as.
func loginsAreTheOwnersAlone(t *testing.T, harness string) {
	var controller struct {
		Socket string `json:"socket"`
		Owner  int    `json:"owner"`
	}
	require.NoError(t, json.Unmarshal(run(t, "controller-socket"), &controller))
	assert.NotEqual(t, os.Getuid(), controller.Owner,
		"the place names an owner uid other than the daemon's own account (T-5)")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/logins"},
		{http.MethodGet, "/logins/" + harness},
		{http.MethodPost, "/logins/" + harness + "/session"},
		{http.MethodPost, "/logins/" + harness + "/session/code"},
	} {
		got := do(t, controller.Socket, route.method, v1alpha1.Prefix+route.path, nil)
		assert.Equal(t, http.StatusForbidden, got.status, "T-5: %s %s: %s", route.method, route.path, got.raw)
		assert.Equal(t, v1alpha1.ErrLoginForbidden, got.code, "T-5: %s", route.path)
	}
	got := do(t, controller.Socket, http.MethodGet, v1alpha1.Prefix+"/state", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var state v1alpha1.State
	got.unmarshal(t, &state)
	assert.Empty(t, state.Logins, "a non-owner's state carries no login (T-5)")
	run(t, "login", "check", harness, v1alpha1.LoginLoggedIn)
	changed := do(t, controller.Socket, http.MethodGet, v1alpha1.Prefix+"/changes?wait=0&after="+state.Cursor, nil)
	require.Equal(t, http.StatusOK, changed.status, changed.raw)
	var changes v1alpha1.Changes
	changed.unmarshal(t, &changes)
	_, count := changeOf(changes, v1alpha1.ChangeLogin, harness)
	assert.Zero(t, count, "a non-owner's changes carry no login (T-5)")
	// Control: the place owner's account reaches the same login and holds it in its state.
	assert.Equal(t, http.StatusOK, api(t, http.MethodGet, "/logins/"+harness, nil).status)
	assert.NotEmpty(t, stateOf(t).Logins, "the owner's state carries the login (T-5)")
}

// objectsReportTheAuthKind holds OBJ-9: the place reports how each Bot reaches its model.
func objectsReportTheAuthKind(t *testing.T, _ string) {
	name := unique("mira")
	assert.Equal(t, v1alpha1.AuthKindSubscription, putBot(t, name, "").AuthKind,
		"a Bot of a harness the place keeps a login for uses the login (OBJ-9)")
	other := unique("mira")
	got := api(t, http.MethodPut, "/objects/Bot/"+other, botHarness(other, "", "Game Lead", "codex"))
	require.Equal(t, http.StatusCreated, got.status, got.raw)
	var entry v1alpha1.Entry
	got.unmarshal(t, &entry)
	assert.Equal(t, v1alpha1.AuthKindAPIKey, entry.AuthKind,
		"a Bot of a harness the place keeps no login for uses the gateway (OBJ-9)")
	assert.Equal(t, v1alpha1.AuthKindAPIKey, getEntry(t, "Bot", other).AuthKind, "a read answers it too (OBJ-9)")
}
