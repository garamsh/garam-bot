//go:build conformance

// Package server is conformance.md's server suite. It reaches the server under test only through the
// protocol and the fixture command CONFORMANCE_FIXTURE names.
package server

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// limitSlack is how many calls past a burst a limit test makes, for what a limit gives back meanwhile.
const limitSlack = 10

func TestServer(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"T-1/the server serves TLS 1.3 and refuses an older handshake", transportTLS13},
		{"T-2/a request member or query parameter the server does not know is refused", unknownMember},
		{"T-3/a call the protocol does not name is not_found", unnamedCall},
		{"CRED-2/a missing, expired, foreign, two-audience, long, pre-start or iat-less credential is refused", credentialRefused},
		{"CRED-2/a credential of an instance that ended is refused", credentialOfEndedInstance},
		{"CRED-2/a credential is reused while it lives", credentialReused},
		{"PROOF-1/a proof that is missing, repeated, unverified, of another typ, or for another method, URL, origin or credential is refused", proofRefused},
		{"PROOF-1/a proof within 60 seconds of the clock is taken and one past it is refused", proofWindow},
		{"PROOF-1/a seen jti is refused", proofReplayed},
		{"PROOF-1/a jti seen 90 seconds ago is refused while its proof is within the window", proofRemembered},
		{"PIN-1/a second key for one instance is refused with invalid_key", pinSecondKey},
		{"PIN-1/a restarted instance pins its new key", pinRestarted},
		{"HOST-1/a workload that is no host is unknown_host", hostNone},
		{"ASSIGN-1/the assignment is the host's Bots in name order, in file form, each with its binding where a controller declared it", assignAnswered},
		{"ASSIGN-2/a read after the current cursor is held, and answered on a change", assignHeldUntilChange},
		{"ASSIGN-2/a read after the current cursor is answered with it once its wait elapses", assignWaitElapses},
		{"ASSIGN-2/a read with no cursor, or another than the current, is answered at once", assignAnsweredAtOnce},
		{"ASSIGN-2/a Bot unassigned leaves the assignment and wakes a held read", assignUnassigned},
		{"ASSIGN-2/a wait that is not a whole number of seconds from 0 to 50 is refused", assignBadWait},
		{"REP-1/a report is taken, and the place writes it", reportTaken},
		{"REP-1/a body that is not a report is refused, and nothing is taken", reportRefused},
		{"REP-1/a report for a bot not assigned to the instance is unknown_bot", reportUnassigned},
		{"REP-3/a bot never reported is Starting", placeStarting},
		{"REP-3/a report older than 60 seconds is Unresponsive", placeUnresponsive},
		{"REP-3/a bot of a host that stopped is Stopped", placeStopped},
		{"TASK-1/a task is taken, and the place keeps it as the bot's activity", taskKept},
		{"TASK-1/a body that is not a task is refused, and nothing is taken", taskRefused},
		{"TASK-1/a task of a bot not assigned to the instance is unknown_bot", taskUnassigned},
		{"TASK-4/a repeated report changes nothing, and a new task cancels the one in hand", taskRepeated},
		{"TASK-5/a task its host's end cut short is cancelled", taskCutShort},
		{"DRAIN-1/a pending stop marks the bot to drain, wakes a held read, and a start clears it", drainMarked},
		{"DRAIN-2/the end of the task in hand completes the pending stop", drainCompletes},
		{"PLACE-1/the assignment of a host at a PC says so, and no other does", placePC},
		{"LIMIT-1/an instance past its request limit is answered 429, refused requests counted", limitInstance},
		{"SEC-1/a refusal carries no credential", secretsNotInRefusal},
	} {
		t.Run(c.name, c.run)
	}
}

func transportTLS13(t *testing.T) {
	old := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12, //nolint:gosec // only the version is under test
	}}}
	_, err := old.Get(baseURL + v1alpha1.AssignmentPath)
	assert.Error(t, err, "a TLS 1.2 handshake is refused (T-1)")
	// Control: the same call over TLS 1.3 is answered.
	assert.Equal(t, http.StatusOK, newHost(t).assignment(t).status)
}

func unknownMember(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	refused := h.call(t, http.MethodGet, v1alpha1.AssignmentPath, map[string]any{"after": "0"})
	assert.Equal(t, http.StatusBadRequest, refused.status, "a body on the assignment: %s", refused.raw)
	assert.Equal(t, v1alpha1.CodeInvalid, refused.code)
	refused = h.assignment(t, "since", "0")
	assert.Equal(t, http.StatusBadRequest, refused.status, "an unknown query parameter: %s", refused.raw)
	assert.Equal(t, v1alpha1.CodeInvalid, refused.code)
	body := available()
	body["phase"] = "Running"
	refused = h.report(t, "mira", body)
	assert.Equal(t, http.StatusBadRequest, refused.status, "an unknown member of a report: %s", refused.raw)
	assert.Equal(t, v1alpha1.CodeInvalid, refused.code)
	// Control: the assignment with an empty object, and the report without the member, are taken.
	assert.Equal(t, http.StatusOK, h.call(t, http.MethodGet, v1alpha1.AssignmentPath, map[string]any{}).status)
	assert.Equal(t, http.StatusNoContent, h.report(t, "mira", available()).status)
}

func unnamedCall(t *testing.T) {
	h := newHost(t)
	for label, c := range map[string]struct{ method, path string }{
		"another path":             {http.MethodGet, v1alpha1.AssignmentPath + "/absent"},
		"another method on a call": {http.MethodPost, v1alpha1.AssignmentPath},
	} {
		refused := h.call(t, c.method, c.path, nil)
		assert.Equal(t, http.StatusNotFound, refused.status, "%s: %s", label, refused.raw)
		assert.Equal(t, v1alpha1.CodeNotFound, refused.code, label)
	}
	// Control: the call the protocol names is answered.
	assert.Equal(t, http.StatusOK, h.assignment(t).status)
}

func credentialRefused(t *testing.T) {
	h := newHost(t)
	for label, c := range map[string]string{
		"not a credential":      "garbage",
		"signed by another key": forged(t, h.credential),
		"for another audience":  credential(t, h.instance, "--audience", "another-audience"),
		"for both audiences":    credential(t, h.instance, "--audience", ownAudience(t, h)+",another-audience"),
		"for both, its last":    credential(t, h.instance, "--audience", "another-audience,"+ownAudience(t, h)),
		"expired":               credential(t, h.instance, "--expired"),
		"living over an hour":   credential(t, h.instance, "--lifetime", "61m"),
		"issued before start":   credential(t, h.instance, "--before-start"),
		"carrying no iat":       credential(t, h.instance, "--no-iat"),
	} {
		refused := h.process.call(t, c, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{})
		assert.Equal(t, http.StatusUnauthorized, refused.status, label)
		assert.Equal(t, v1alpha1.CodeInvalidCredential, refused.code, label)
	}
	missing := h.process.call(t, "", http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{})
	assert.Equal(t, v1alpha1.CodeInvalidCredential, missing.code, "missing")
	// Control: the instance's credential as the place issues it is taken.
	assert.Equal(t, http.StatusOK, h.assignment(t).status)
}

// forged is the credential's claims and header signed again by a key the place does not hold.
func forged(t *testing.T, credential string) string {
	t.Helper()
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256, jose.RS256})
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, token.UnsafeClaimsWithoutVerification(&claims))
	options := new(jose.SignerOptions).WithHeader("kid", token.Headers[0].KeyID)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: newProcess(t).key}, options)
	require.NoError(t, err)
	signed, err := jwt.Signed(signer).Claims(claims).Serialize()
	require.NoError(t, err)
	return signed
}

// ownAudience is the audience the place's credentials name for the server.
func ownAudience(t *testing.T, h *host) string {
	t.Helper()
	token, err := jwt.ParseSigned(h.credential, []jose.SignatureAlgorithm{jose.ES256, jose.RS256})
	require.NoError(t, err)
	var claims jwt.Claims
	require.NoError(t, token.UnsafeClaimsWithoutVerification(&claims))
	require.Len(t, claims.Audience, 1)
	return claims.Audience[0]
}

func credentialOfEndedInstance(t *testing.T) {
	h := newHost(t)
	require.Equal(t, http.StatusOK, h.assignment(t).status) // control
	run(t, "end", h.instance)
	refused := h.assignment(t)
	assert.Equal(t, http.StatusUnauthorized, refused.status)
	assert.Equal(t, v1alpha1.CodeInvalidCredential, refused.code)
}

func credentialReused(t *testing.T) {
	h := newHost(t)
	for range 3 {
		assert.Equal(t, http.StatusOK, h.assignment(t).status, "a credential is not spent by use (CRED-2)")
	}
}

func proofRefused(t *testing.T) {
	h := newHost(t)
	// Setup: the process's key is pinned to the instance.
	require.Equal(t, http.StatusOK, h.assignment(t).status)
	other := credential(t, h.instance)
	thief := newProcess(t)
	for label, o := range map[string]proofOptions{
		"no proof":                             {none: true},
		"two proofs":                           {twice: true},
		"a signature that does not verify":     {corrupt: true},
		"another key's jwk over the signature": {jwk: &thief.key.PublicKey},
		"the pinned key's jwk over another key's signature": {signer: thief.key, jwk: &h.process.key.PublicKey},
		"another typ":        {typ: "JWT"},
		"a query in htu":     {url: baseURL + v1alpha1.AssignmentPath + "?wait=0"},
		"another method":     {method: http.MethodPost},
		"another path":       {url: baseURL + v1alpha1.BotsPath + "mira" + v1alpha1.AvailabilitySuffix},
		"another origin":     {url: "https://another.invalid" + v1alpha1.AssignmentPath},
		"another credential": {credential: other},
	} {
		refused := h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, o)
		assert.Equal(t, http.StatusUnauthorized, refused.status, label)
		assert.Equal(t, v1alpha1.CodeInvalidDPoPProof, refused.code, label)
	}
	// Control: the proof for this request is taken.
	assert.Equal(t, http.StatusOK, h.assignment(t).status)
}

func proofWindow(t *testing.T) {
	h := newHost(t)
	for _, offset := range []time.Duration{-55 * time.Second, 55 * time.Second} {
		taken := h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{iat: offset})
		assert.Equal(t, http.StatusOK, taken.status, "a proof %v from the clock is taken", offset)
	}
	for _, offset := range []time.Duration{-65 * time.Second, 65 * time.Second} {
		refused := h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{iat: offset})
		assert.Equal(t, v1alpha1.CodeInvalidDPoPProof, refused.code, "a proof %v from the clock is refused", offset)
	}
}

func proofReplayed(t *testing.T) {
	h := newHost(t)
	proof := h.process.proof(t, http.MethodGet, baseURL+v1alpha1.AssignmentPath, h.credential, proofOptions{})
	assert.Equal(t, http.StatusOK, h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{reuse: proof}).status)
	refused := h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{reuse: proof})
	assert.Equal(t, v1alpha1.CodeInvalidDPoPProof, refused.code, "a jti seen is refused")
}

func proofRemembered(t *testing.T) {
	h := newHost(t)
	proof := h.process.proof(t, http.MethodGet, baseURL+v1alpha1.AssignmentPath, h.credential, proofOptions{iat: 55 * time.Second})
	require.Equal(t, http.StatusOK, h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{reuse: proof}).status)
	// Its iat is 35 seconds behind the moved clock, so only the jti's memory refuses it.
	advanceClock(t, 90*time.Second)
	refused := h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{reuse: proof})
	assert.Equal(t, v1alpha1.CodeInvalidDPoPProof, refused.code, "a jti seen 90 seconds ago is remembered")
	// Control: a fresh proof for the moved clock is taken.
	assert.Equal(t, http.StatusOK, h.assignment(t).status)
}

func pinSecondKey(t *testing.T) {
	h := newHost(t)
	require.Equal(t, http.StatusOK, h.assignment(t).status)
	thief := newProcess(t)
	refused := thief.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{})
	assert.Equal(t, http.StatusUnauthorized, refused.status)
	assert.Equal(t, v1alpha1.CodeInvalidKey, refused.code)
	// Control: the pinned key is still taken, and another host pins its own.
	assert.Equal(t, http.StatusOK, h.assignment(t).status)
	assert.Equal(t, http.StatusOK, newHost(t).assignment(t).status)
}

func pinRestarted(t *testing.T) {
	h := newHost(t)
	require.Equal(t, http.StatusOK, h.assignment(t).status)
	run(t, "restart", h.instance)
	restarted := newProcess(t)
	assert.Equal(t, http.StatusOK, restarted.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{}).status,
		"a restarted instance pins its new process's key")
	refused := h.assignment(t)
	assert.Equal(t, v1alpha1.CodeInvalidKey, refused.code, "the earlier process's key is no longer the instance's")
}

func hostNone(t *testing.T) {
	workload := &host{instance: instanceOf(t, "host", "--none"), process: newProcess(t)}
	workload.credential = credential(t, workload.instance)
	refused := workload.assignment(t)
	assert.Equal(t, http.StatusForbidden, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.CodeUnknownHost, refused.code)
	refused = workload.report(t, "mira", available())
	assert.Equal(t, v1alpha1.CodeUnknownHost, refused.code, "a report from a workload that is no host")
	// Control: a host's credential is taken.
	assert.Equal(t, http.StatusOK, newHost(t).assignment(t).status)
}

func assignAnswered(t *testing.T) {
	h, other := newHost(t), newHost(t)
	h.assign(t, "zora", "--generation", "3")
	h.assign(t, "mira", "--binding", "acme")
	other.assign(t, "ines")
	answer := h.current(t)
	assert.Equal(t, h.namespace, answer.Namespace)
	assert.NotEmpty(t, answer.Cursor)
	require.Len(t, answer.Bots, 2, "the host's Bots, and no other host's")
	var names []string
	for _, assigned := range answer.Bots {
		object, err := manifest.Parse(assigned.Bot)
		require.NoError(t, err, "each Bot is in interface 1's file form (ASSIGN-1): %s", assigned.Bot)
		bot, ok := object.(*declaration.Bot)
		require.True(t, ok, "each one is a Bot")
		assert.Equal(t, h.namespace, bot.Namespace, "each Bot is of the host's namespace")
		names = append(names, bot.Name)
		switch bot.Name {
		case "mira":
			require.NotEmpty(t, assigned.Binding, "a Bot a controller declared carries its binding")
			var binding daemon.Binding
			require.NoError(t, json.Unmarshal(assigned.Binding, &binding))
			assert.Equal(t, "acme", binding.Name)
			assert.Equal(t, "acme", bot.Labels[declaration.LabelManagedBy], "the binding is the one the Bot's owner names")
			assert.NotEmpty(t, binding.BotTokenURL)
		case "zora":
			assert.Empty(t, assigned.Binding, "a Bot the place declared carries no binding")
			assert.EqualValues(t, 3, bot.Generation, "the Bot carries its generation")
		}
	}
	assert.Equal(t, []string{"mira", "zora"}, names, "the Bots are in name order")
	assert.NotContains(t, string(other.current(t).Bots[0].Bot), `"mira"`, "control: the other host holds its own Bot")
}

func assignHeldUntilChange(t *testing.T) {
	h := newHost(t)
	first := h.current(t)
	answers := h.held(t, first.Cursor, 50)
	select {
	case a := <-answers:
		require.FailNow(t, "a read after the current cursor is held (ASSIGN-2)", "answered %d: %s", a.status, a.raw)
	case <-time.After(2 * time.Second):
	}
	h.assign(t, "mira")
	a := within(t, answers, 10*time.Second)
	require.Equal(t, http.StatusOK, a.status, a.raw)
	changed := assignmentOf(t, a.answered)
	assert.NotEqual(t, first.Cursor, changed.Cursor, "a change moves the cursor")
	assert.Len(t, changed.Bots, 1, "the change is answered")
	assert.Less(t, a.took, 20*time.Second, "answered on the change, not at the end of its wait")
}

func assignWaitElapses(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	first := h.current(t)
	a := within(t, h.held(t, first.Cursor, 2), 15*time.Second)
	require.Equal(t, http.StatusOK, a.status, a.raw)
	assert.GreaterOrEqual(t, a.took, 1500*time.Millisecond, "held for its wait")
	again := assignmentOf(t, a.answered)
	assert.Equal(t, first.Cursor, again.Cursor, "nothing changed, so the cursor is the same")
	assert.Len(t, again.Bots, 1, "with the same Bots")
	// Control: a wait of 0 is answered at once.
	assert.Less(t, within(t, h.held(t, first.Cursor, 0), 10*time.Second).took, 5*time.Second)
}

func assignAnsweredAtOnce(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	current := h.current(t).Cursor
	for label, cursor := range map[string]string{"another cursor": current + "0", "an unknown cursor": "unknown"} {
		a := within(t, h.held(t, cursor, 50), 15*time.Second)
		require.Equal(t, http.StatusOK, a.status, "%s: %s", label, a.raw)
		assert.Less(t, a.took, 5*time.Second, "%s is answered at once", label)
		assert.Equal(t, current, assignmentOf(t, a.answered).Cursor, label)
	}
	start := time.Now()
	assert.Equal(t, http.StatusOK, h.assignment(t, v1alpha1.QueryWait, "50").status)
	assert.Less(t, time.Since(start), 5*time.Second, "a read with no cursor is answered at once")
}

func assignUnassigned(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	h.assign(t, "zora")
	answers := h.held(t, h.current(t).Cursor, 50)
	run(t, "unassign", h.instance, "mira")
	a := within(t, answers, 10*time.Second)
	require.Equal(t, http.StatusOK, a.status, a.raw)
	left := assignmentOf(t, a.answered)
	require.Len(t, left.Bots, 1, "the unassigned Bot leaves")
	assert.Contains(t, string(left.Bots[0].Bot), `"zora"`, "control: the other stays")
}

func assignBadWait(t *testing.T) {
	h := newHost(t)
	for _, wait := range []string{"-1", "51", "1.5", "soon", ""} {
		refused := h.assignment(t, v1alpha1.QueryWait, wait)
		assert.Equal(t, http.StatusBadRequest, refused.status, "wait=%q: %s", wait, refused.raw)
		assert.Equal(t, v1alpha1.CodeInvalid, refused.code, "wait=%q", wait)
	}
	refused := h.assignment(t, v1alpha1.QueryWait, "1", v1alpha1.QueryWait, "2")
	assert.Equal(t, v1alpha1.CodeInvalid, refused.code, "wait given twice")
	// Control: the bounds themselves are taken.
	assert.Equal(t, http.StatusOK, h.assignment(t, v1alpha1.QueryWait, "0").status)
	assert.Equal(t, http.StatusOK, h.assignment(t, v1alpha1.QueryWait, "50").status)
}

// available is a report the host makes for an available bot, as a map so a case may change it.
func available() map[string]any {
	return map[string]any{"available": true, "reason": v1alpha1.ReasonAvailable, "since": time.Now().UTC().Format(time.RFC3339)}
}

func reportTaken(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira", "--generation", "2")
	body := available()
	body["observedGeneration"], body["message"] = 2, "serving"
	require.Equal(t, http.StatusNoContent, h.report(t, "mira", body).status)
	assert.Equal(t, availability{Available: true, Reason: "Available", ObservedGeneration: 2, Message: "serving"}, h.availability(t, "mira"))
	waiting := map[string]any{"available": false, "reason": "WaitingForWorkspace", "since": time.Now().UTC().Format(time.RFC3339)}
	require.Equal(t, http.StatusNoContent, h.report(t, "mira", waiting).status)
	assertUnavailable(t, "WaitingForWorkspace", h.availability(t, "mira"), "the latest report is the one written")
}

func reportRefused(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	with := func(change func(map[string]any)) map[string]any {
		body := available()
		change(body)
		return body
	}
	for label, body := range map[string]any{
		"not JSON":                        []byte("available"),
		"no reason":                       with(func(b map[string]any) { delete(b, "reason") }),
		"a reason not in a reason's form": with(func(b map[string]any) { b["available"], b["reason"] = false, "waiting for workspace" }),
		"available with another reason":   with(func(b map[string]any) { b["reason"] = "Failed" }),
		"not available, reason Available": with(func(b map[string]any) { b["available"] = false }),
		"no since":                        with(func(b map[string]any) { delete(b, "since") }),
		"a since not RFC 3339":            with(func(b map[string]any) { b["since"] = "yesterday" }),
		"a negative observedGeneration":   with(func(b map[string]any) { b["observedGeneration"] = -1 }),
		"a message over 1 KiB":            with(func(b map[string]any) { b["message"] = strings.Repeat("m", v1alpha1.MaxMessageBytes+1) }),
	} {
		refused := h.report(t, "mira", body)
		assert.Equal(t, http.StatusBadRequest, refused.status, "%s: %s", label, refused.raw)
		assert.Equal(t, v1alpha1.CodeInvalid, refused.code, label)
	}
	assert.Equal(t, "Starting", h.availability(t, "mira").Reason, "no refused report is taken")
	// Control: a message of 1 KiB is taken.
	body := with(func(b map[string]any) { b["message"] = strings.Repeat("m", v1alpha1.MaxMessageBytes) })
	assert.Equal(t, http.StatusNoContent, h.report(t, "mira", body).status)
}

func reportUnassigned(t *testing.T) {
	h, other := newHost(t), newHost(t)
	h.assign(t, "mira")
	other.assign(t, "zora")
	for label, name := range map[string]string{"a bot assigned to no host": "ines", "a bot of another host": "zora"} {
		refused := h.report(t, name, available())
		assert.Equal(t, http.StatusForbidden, refused.status, "%s: %s", label, refused.raw)
		assert.Equal(t, v1alpha1.CodeUnknownBot, refused.code, label)
	}
	assert.Equal(t, "Starting", other.availability(t, "zora").Reason, "another host's bot takes no report from this one")
	// Control: the host's own bot takes its report.
	assert.Equal(t, http.StatusNoContent, h.report(t, "mira", available()).status)
}

// assertUnavailable holds the reason of a condition the place wrote. Its observedGeneration and
// message are the place's own where no report names them, as interface 12 DMN-1 has a daemon set a
// generation on every condition.
func assertUnavailable(t *testing.T, reason string, got availability, label string) {
	t.Helper()
	assert.False(t, got.Available, label)
	assert.Equal(t, reason, got.Reason, label)
}

func placeStarting(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	assertUnavailable(t, "Starting", h.availability(t, "mira"), "a bot never reported")
}

func placeUnresponsive(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	require.Equal(t, http.StatusNoContent, h.report(t, "mira", available()).status)
	advanceClock(t, 50*time.Second)
	assert.True(t, h.availability(t, "mira").Available, "control: a report 50 seconds old stands")
	advanceClock(t, 15*time.Second)
	assertUnavailable(t, "Unresponsive", h.availability(t, "mira"), "a report 65 seconds old")
	require.Equal(t, http.StatusNoContent, h.report(t, "mira", available()).status)
	assert.True(t, h.availability(t, "mira").Available, "a fresh report stands again")
}

func placeStopped(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	require.Equal(t, http.StatusNoContent, h.report(t, "mira", available()).status)
	run(t, "end", h.instance)
	got := h.availability(t, "mira")
	assert.False(t, got.Available)
	assert.Equal(t, "Stopped", got.Reason)
}

func taskKept(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", v1alpha1.Task{Summary: "review the change"}).status)
	kept := h.activity(t, "mira")
	require.NotNil(t, kept.Current, "the task in hand is kept (TASK-4)")
	assert.Equal(t, "review the change", kept.Current.Summary)
	assert.Empty(t, kept.Finished)
	links := []daemon.Link{{URL: "https://example.test/pr/1", Title: "the change"}}
	ended := v1alpha1.Task{Summary: "reviewed the change", Outcome: daemon.OutcomeFailed, Links: links}
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", ended).status)
	kept = h.activity(t, "mira")
	assert.Nil(t, kept.Current)
	require.Len(t, kept.Finished, 1)
	assert.Equal(t, ended.Summary, kept.Finished[0].Summary)
	assert.Equal(t, daemon.OutcomeFailed, kept.Finished[0].Outcome)
	assert.Equal(t, links, kept.Finished[0].Links)
}

func taskRefused(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	for label, body := range map[string]any{
		"not JSON":                      []byte("task"),
		"no summary":                    map[string]any{},
		"a summary of two lines":        map[string]any{"summary": "one\ntwo"},
		"a summary over 200 characters": map[string]any{"summary": strings.Repeat("s", v1alpha1.MaxSummary+1)},
		"links on a task in hand":       map[string]any{"summary": "review", "links": []daemon.Link{{URL: "https://example.test"}}},
		"a link of another scheme":      map[string]any{"summary": "review", "outcome": "done", "links": []daemon.Link{{URL: "file:///x"}}},
		"an unknown member":             map[string]any{"summary": "review", "message": "the body"},
	} {
		refused := h.task(t, "mira", "t-1", body)
		assert.Equal(t, http.StatusBadRequest, refused.status, "%s: %s", label, refused.raw)
		assert.Equal(t, v1alpha1.CodeInvalid, refused.code, label)
	}
	refused := h.task(t, "mira", "T_1", v1alpha1.Task{Summary: "review"})
	assert.Equal(t, v1alpha1.CodeInvalid, refused.code, "an identifier that is no DNS label: %s", refused.raw)
	// Control: a summary of 200 characters under a DNS label is taken.
	body := v1alpha1.Task{Summary: strings.Repeat("s", v1alpha1.MaxSummary)}
	assert.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", body).status)
}

func taskUnassigned(t *testing.T) {
	h, other := newHost(t), newHost(t)
	h.assign(t, "mira")
	other.assign(t, "zora")
	for label, name := range map[string]string{"a bot assigned to no host": "ines", "a bot of another host": "zora"} {
		refused := h.task(t, name, "t-1", v1alpha1.Task{Summary: "review"})
		assert.Equal(t, http.StatusForbidden, refused.status, "%s: %s", label, refused.raw)
		assert.Equal(t, v1alpha1.CodeUnknownBot, refused.code, label)
	}
	// Control: the host's own bot takes its task.
	assert.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", v1alpha1.Task{Summary: "review"}).status)
}

func taskRepeated(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	report := func(id string, task v1alpha1.Task) {
		t.Helper()
		require.Equal(t, http.StatusNoContent, h.task(t, "mira", id, task).status)
	}
	first := v1alpha1.Task{Summary: "first"}
	report("t-1", first)
	report("t-1", first)
	assert.Empty(t, h.activity(t, "mira").Finished, "a repeated start cancels nothing")
	report("t-2", v1alpha1.Task{Summary: "second"})
	kept := h.activity(t, "mira")
	require.Len(t, kept.Finished, 1, "the replaced task is recorded")
	assert.Equal(t, daemon.OutcomeCancelled, kept.Finished[0].Outcome)
	require.NotNil(t, kept.Current)
	assert.Equal(t, "second", kept.Current.Summary)
	done := v1alpha1.Task{Summary: "second", Outcome: daemon.OutcomeDone}
	report("t-2", done)
	report("t-2", done)
	report("t-1", first)
	kept = h.activity(t, "mira")
	assert.Len(t, kept.Finished, 2, "a task that ended is recorded once")
	assert.Nil(t, kept.Current, "a late start of an ended task does not bring it back")
}

func taskCutShort(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", v1alpha1.Task{Summary: "review"}).status)
	require.NotNil(t, h.activity(t, "mira").Current) // control: the task is in hand before the restart
	run(t, "restart", h.instance)
	kept := h.activity(t, "mira")
	assert.Nil(t, kept.Current)
	require.Len(t, kept.Finished, 1)
	assert.Equal(t, daemon.OutcomeCancelled, kept.Finished[0].Outcome)
}

func drainMarked(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	h.assign(t, "zora")
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", v1alpha1.Task{Summary: "review"}).status)
	before := h.current(t)
	assert.Equal(t, map[string]bool{"mira": false, "zora": false}, drains(t, before), "control: nothing drains yet")
	answers := h.held(t, before.Cursor, 50)
	run(t, "stop-after-current", h.instance, "mira")
	a := within(t, answers, 5*time.Second)
	require.Equal(t, http.StatusOK, a.status, a.raw)
	marked := assignmentOf(t, a.answered)
	assert.Equal(t, map[string]bool{"mira": true, "zora": false}, drains(t, marked), "the stopping Bot alone drains, and stays")
	run(t, "start", h.instance, "mira")
	cleared := h.current(t)
	assert.NotEqual(t, marked.Cursor, cleared.Cursor)
	assert.Equal(t, map[string]bool{"mira": false, "zora": false}, drains(t, cleared), "a start clears the drain")
}

func drainCompletes(t *testing.T) {
	h := newHost(t)
	h.assign(t, "mira")
	h.assign(t, "zora")
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", v1alpha1.Task{Summary: "review"}).status)
	run(t, "stop-after-current", h.instance, "mira")
	require.Len(t, h.current(t).Bots, 2, "control: the Bot stays while its task is in hand")
	done := v1alpha1.Task{Summary: "review", Outcome: daemon.OutcomeDone}
	require.Equal(t, http.StatusNoContent, h.task(t, "mira", "t-1", done).status)
	assert.Equal(t, map[string]bool{"zora": false}, drains(t, h.current(t)), "the stopped Bot leaves the assignment")
	run(t, "stop-after-current", h.instance, "zora")
	assert.Empty(t, h.current(t).Bots, "with no task in hand the stop completes at once")
}

func placePC(t *testing.T) {
	pc := &host{process: newProcess(t), instance: instanceOf(t, "host", "conformance-pc", "--pc")}
	pc.credential = credential(t, pc.instance)
	assert.True(t, pc.current(t).PC, "a host at a PC is told so")
	// Control: a host the fixture starts without --pc is told nothing.
	assert.NotContains(t, newHost(t).assignment(t).raw, `"pc"`)
}

// drains is each assigned Bot's name and whether it drains.
func drains(t *testing.T, a v1alpha1.Assignment) map[string]bool {
	t.Helper()
	bots := map[string]bool{}
	for _, assigned := range a.Bots {
		object, err := manifest.Parse(assigned.Bot)
		require.NoError(t, err)
		bot, ok := object.(*declaration.Bot)
		require.True(t, ok)
		bots[bot.Name] = assigned.Drain
	}
	return bots
}

func limitInstance(t *testing.T) {
	l := serverLimits(t)
	h := newHost(t)
	thief := newProcess(t)
	// Setup: the process's key is pinned to the instance.
	require.Equal(t, http.StatusOK, h.assignment(t).status)
	calls := []struct {
		code v1alpha1.Code
		call func() answered
	}{
		{v1alpha1.CodeUnknownBot, func() answered { return h.report(t, "absent", available()) }},
		{v1alpha1.CodeInvalidDPoPProof, func() answered {
			return h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{method: http.MethodPost})
		}},
		{v1alpha1.CodeInvalidKey, func() answered {
			return thief.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{})
		}},
	}
	// A server that counted only the calls it took would never refuse these.
	var limited answered
	for i := range l.InstanceBurst + limitSlack {
		c := calls[i%len(calls)]
		if a := c.call(); a.status == http.StatusTooManyRequests {
			limited = a
			break
		} else {
			require.Equal(t, c.code, a.code, a.raw)
		}
	}
	require.Equal(t, http.StatusTooManyRequests, limited.status, "an instance's requests are limited, refused ones counted (LIMIT-1)")
	assert.Equal(t, v1alpha1.CodeTemporarilyUnavailable, limited.code)
	assert.NotEmpty(t, limited.header.Get(v1alpha1.HeaderRetryAfter))
	assert.Equal(t, http.StatusOK, newHost(t).assignment(t).status, "control: another instance is not limited")
}

func secretsNotInRefusal(t *testing.T) {
	h := newHost(t)
	require.Equal(t, http.StatusOK, h.assignment(t).status)
	for _, refused := range []answered{
		newProcess(t).call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{}),
		h.report(t, "absent", available()),
		h.process.call(t, h.credential, http.MethodGet, v1alpha1.AssignmentPath, nil, proofOptions{corrupt: true}),
	} {
		require.GreaterOrEqual(t, refused.status, 400, refused.raw)
		assert.NotContains(t, refused.raw, h.credential)
	}
}
