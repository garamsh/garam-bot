package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// scene is a client against the suite's daemon and a clock the suite moves.
type scene struct {
	t     *testing.T
	c     Client
	clk   *clock
	d     *daemon
	place Place
	ctx   context.Context
}

func newScene(t *testing.T, c Client) *scene {
	t.Helper()
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &scene{t: t, c: c, clk: clk, d: newDaemon(t), place: Place{Now: clk.Now, Sleep: clk.Sleep}, ctx: ctx}
}

// drive runs call, moving the clock a minute at each tick until it returns, so a client that waits
// between attempts does not hold the case up.
func (s *scene) drive(call func() error) error {
	s.t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	deadline := time.After(eventually)
	for {
		select {
		case err := <-done:
			return err
		case <-deadline:
			s.t.Fatal("timed out: the client did not return")
		case <-time.After(tick):
			s.clk.Advance(time.Minute)
		}
	}
}

// watch starts the client's watch, and answers its view.
func (s *scene) watch() View {
	s.t.Helper()
	view, err := s.c.Watch(s.ctx, s.place)
	if err != nil {
		s.t.Fatalf("the watch did not start: %v", err)
	}
	return view
}

// holds waits until view holds every object of keys.
func (s *scene) holds(view View, keys ...string) {
	s.t.Helper()
	await(s.t, func() bool {
		objects := view.Objects()
		for _, k := range keys {
			if _, ok := objects[k]; !ok {
				return false
			}
		}
		return true
	}, "the client's view does not hold %v", keys)
}

// changesAfter answers the cursors the client's changes requests carried.
func (s *scene) changesAfter() []string {
	var cursors []string
	for _, r := range s.d.sent(changesGet) {
		cursors = append(cursors, firstOf(r.query["after"]))
	}
	return cursors
}

func firstOf(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func readsDiscoveryFirst(t *testing.T, c Client) {
	s := newScene(t, c)
	if err := s.drive(func() error { return c.Check(s.ctx, s.place) }); err != nil {
		t.Fatalf("CLI-1: a daemon serving v1alpha1 0.1.0 is supported: %v", err)
	}
	watched := newScene(t, c)
	watched.holds(watched.watch(), "Bot/mira")
	if sent := watched.d.sent(""); sent[0].method+" "+sent[0].path != versions {
		t.Fatalf("VER-3: the client's first request is %s %s, not discovery", sent[0].method, sent[0].path)
	}
}

func unsupportedIsNotUnreachable(t *testing.T, c Client) {
	for _, release := range []string{"0.1.9", "0.2.0"} {
		s := newScene(t, c)
		s.d.otherwise(versions, reply{status: http.StatusOK, body: `{"versions":[{"version":"v1alpha1","specRelease":"` + release + `"}],"daemon":{"version":"suite"},"declaration":{"versions":[]}}`})
		if err := s.drive(func() error { return c.Check(s.ctx, s.place) }); err != nil {
			t.Fatalf("VER-3: a release is compared on major and minor alone, and %s has every feature of 0.1: %v", release, err)
		}
	}
	for label, body := range map[string]string{
		"an older release":  `{"versions":[{"version":"v1alpha1","specRelease":"0.0.4"}],"daemon":{"version":"suite"},"declaration":{"versions":[]}}`,
		"another version":   `{"versions":[{"version":"v1beta1","specRelease":"1.0.0"}],"daemon":{"version":"suite"},"declaration":{"versions":[]}}`,
		"no version at all": `{"versions":[],"daemon":{"version":"suite"},"declaration":{"versions":[]}}`,
	} {
		s := newScene(t, c)
		s.d.otherwise(versions, reply{status: http.StatusOK, body: body})
		if err := s.drive(func() error { return c.Check(s.ctx, s.place) }); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("VER-3: a daemon serving %s is reported unsupported, not as %v", label, err)
		}
	}
	down := newScene(t, c)
	down.d.otherwise(versions, failure(http.StatusServiceUnavailable, v1alpha1.ErrTemporarilyUnavailable))
	if err := down.drive(func() error { return c.Check(down.ctx, down.place) }); err == nil || errors.Is(err, ErrUnsupported) {
		t.Fatalf("T-9: a daemon answering 503 is unreachable, not supported or unsupported: %v", err)
	}
	gone := newScene(t, c)
	t.Setenv(v1alpha1.SocketEnv, filepath.Join(os.TempDir(), "no-daemon-here", "api.sock"))
	if err := gone.drive(func() error { return c.Check(gone.ctx, gone.place) }); err == nil || errors.Is(err, ErrUnsupported) {
		t.Fatalf("T-9: a missing socket is unreachable, not supported or unsupported: %v", err)
	}
}

func ignoresWhatItDoesNotKnow(t *testing.T, c Client) {
	s := newScene(t, c)
	s.d.otherwise(versions, reply{status: http.StatusOK, body: `{"versions":[{"version":"v1alpha1","specRelease":"0.1.0","aLaterMember":true}],"daemon":{"version":"suite"},"declaration":{"versions":[]},"aLaterMember":{}}`})
	s.d.otherwise(statePath, reply{status: http.StatusOK, body: `{"place":{"id":"7f1d0c56-2f5e-4c43-9b3e-5d8f8a6d2a11","kind":"spaceStation","namespace":"default","providers":[],"host":{"state":"orbiting","since":"2026-11-29T00:00:00Z","aLaterMember":1},"aLaterMember":[1]},` +
		`"objects":[` + entryJSON("mira") + `],"workspaces":[],"bindings":[],"registrations":[],"cursor":"boot.1","aLaterMember":"x"}`})
	s.d.then(changesGet, reply{status: http.StatusOK, body: `{"cursor":"boot.3","changes":[{"type":"aLaterType","key":"x","value":{"a":1}},` +
		`{"type":"object","key":"Bot/nova","value":` + entryJSON("nova") + `,"aLaterMember":1}],"aLaterMember":2}`})
	view := s.watch()
	s.holds(view, "Bot/mira", "Bot/nova")
	p := view.Place()
	if p.Kind != "unknown" || p.Host.State != "unknown" {
		t.Fatalf("VER-5: an open enumeration's unknown value is read as unknown, not kind %q and host.state %q", p.Kind, p.Host.State)
	}
	if _, ok := view.Objects()["x"]; ok {
		t.Fatal("WATCH-2: a change of an unknown type is skipped")
	}
}

// readsTheAuthKind holds OBJ-9 and VER-5: a client reads how each Bot reaches its model, and reads
// an open enumeration's unknown value as unknown.
func readsTheAuthKind(t *testing.T, c Client) {
	s := newScene(t, c)
	s.d.otherwise(versions, servedRelease("0.4.0"))
	s.d.otherwise(statePath, reply{status: http.StatusOK, body: `{"place":` + placeJSON + `,"objects":[` +
		entryAuthKindJSON("mira", v1alpha1.AuthKindSubscription) + `,` + entryAuthKindJSON("nova", "aLaterKind") +
		`],"workspaces":[],"bindings":[],"registrations":[],"cursor":"boot.1"}`})
	view := s.watch()
	s.holds(view, "Bot/mira", "Bot/nova")
	if got := view.Objects()["Bot/mira"].AuthKind; got != v1alpha1.AuthKindSubscription {
		t.Fatalf("OBJ-9: a client reads a Bot's auth kind, not %q", got)
	}
	if got := view.Objects()["Bot/nova"].AuthKind; got != unknown {
		t.Fatalf("VER-5: an unknown auth kind is read as unknown, not %q", got)
	}
}

func rereadsStateOnExpiry(t *testing.T, c Client) {
	s := newScene(t, c)
	s.d.then(statePath, reply{status: http.StatusOK, body: stateJSON("first.1", "mira")}, reply{status: http.StatusOK, body: stateJSON("second.1", "nova")})
	s.d.then(changesGet, failure(http.StatusGone, v1alpha1.ErrCursorExpired))
	view := s.watch()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(tick):
				s.clk.Advance(time.Minute)
			}
		}
	}()
	s.holds(view, "Bot/nova")
	await(t, func() bool { return len(s.changesAfter()) >= 2 }, "the client did not follow the state it read again")
	cursors := s.changesAfter()
	if cursors[0] != "first.1" || cursors[1] != "second.1" {
		t.Fatalf("CLI-3: after a 410 the client continues from the new state's cursor, not %v", cursors)
	}
	if _, kept := view.Objects()["Bot/mira"]; kept {
		t.Fatal("CLI-3: the state read again takes the place of the old one: Bot/mira is held still")
	}
	for _, cursor := range cursors[1:] {
		if cursor == "first.1" {
			t.Fatalf("CLI-3: the client repeated the expired cursor: %v", cursors)
		}
	}
}

func repollsAtOnce(t *testing.T, c Client) {
	s := newScene(t, c)
	s.d.then(changesGet,
		reply{status: http.StatusOK, body: `{"cursor":"boot.1","changes":[]}`},
		reply{status: http.StatusOK, body: `{"cursor":"boot.2","changes":[{"type":"object","key":"Bot/nova","value":` + entryJSON("nova") + `}]}`})
	view := s.watch()
	await(t, func() bool { return len(s.changesAfter()) >= 3 }, "CLI-4: the client did not repeat changes at once after an answer (it made %d requests)", len(s.changesAfter()))
	s.holds(view, "Bot/nova")
	if cursors := s.changesAfter(); cursors[1] != "boot.1" || cursors[2] != "boot.2" {
		t.Fatalf("WATCH-2: each request carries the cursor of the answer before it: %v", cursors)
	}
}

// failed answers each wait the client asked for after the failures script, moving the clock past each.
func failed(t *testing.T, c Client, script ...reply) []time.Duration {
	t.Helper()
	s := newScene(t, c)
	s.d.then(changesGet, script...)
	s.watch()
	var waits []time.Duration
	for n := 1; n <= len(script); n++ {
		await(t, func() bool { return len(s.changesAfter()) >= n }, "the client did not send changes %d", n)
		wait := s.clk.waited(t, n)[n-1]
		if got := len(s.changesAfter()); got != n {
			t.Fatalf("T-9: the client made %d changes requests before its wait %d, not %d: it does not wait before repeating one", got, n, n)
		}
		waits = append(waits, wait)
		s.clk.Advance(wait)
	}
	await(t, func() bool { return len(s.changesAfter()) > len(script) }, "the client did not repeat changes after its last wait")
	return waits
}

func waitsDoubling(t *testing.T, c Client) {
	waits := failed(t, c,
		failure(http.StatusInternalServerError, "internal"), failure(http.StatusServiceUnavailable, v1alpha1.ErrTemporarilyUnavailable),
		reply{hangUp: true}, failure(http.StatusBadGateway, "internal"), failure(http.StatusInternalServerError, "internal"),
		reply{hangUp: true}, failure(http.StatusInternalServerError, "internal"))
	least := time.Second
	for i, wait := range waits {
		if wait < least {
			t.Fatalf("T-9: wait %d is %v, less than %v: the client waits from 1 second, doubling to at least 30 (%v)", i+1, wait, least, waits)
		}
		least = min(2*least, 30*time.Second)
	}
}

func waitsRetryAfter(t *testing.T, c Client) {
	tooMany := failure(http.StatusTooManyRequests, v1alpha1.ErrTooManyRequests)
	tooMany.retryAfter = 7
	unavailable := failure(http.StatusServiceUnavailable, v1alpha1.ErrTemporarilyUnavailable)
	unavailable.retryAfter = 45
	waits := failed(t, c, tooMany, unavailable)
	if waits[0] < 7*time.Second || waits[1] < 45*time.Second {
		t.Fatalf("T-9: the client waits a Retry-After at least: it waited %v for 7s and 45s", waits)
	}
}

func deleteNamesOwner(t *testing.T, c Client) {
	s := newScene(t, c)
	route := "DELETE " + v1alpha1.Prefix + "/objects/Bot/mira"
	s.d.otherwise(route, reply{status: http.StatusNoContent})
	if err := s.drive(func() error { return c.Delete(s.ctx, s.place, "studio", v1alpha1.KindBot, "mira") }); err != nil {
		t.Fatalf("the delete failed: %v", err)
	}
	sent := s.d.sent(route)
	if len(sent) != 1 || firstOf(sent[0].query["owner"]) != "studio" {
		t.Fatalf("CLI-5: a controller's DELETE carries ?owner= its binding: %+v", sent)
	}
}

func neverRepeatsAClaim(t *testing.T, c Client) {
	const id = "4b0c6f7e-2a1d-4e3b-9c8f-1a2b3c4d5e6f"
	route := "POST " + v1alpha1.Prefix + "/registrations/" + id + "/claim"
	claimed := newScene(t, c)
	claimed.d.then(route, reply{status: http.StatusOK, body: `{"token":"one-time"}`})
	var token string
	err := claimed.drive(func() error {
		var err error
		token, err = c.Claim(claimed.ctx, claimed.place, id)
		return err
	})
	if err != nil || token != "one-time" {
		t.Fatalf("the claim answers the token: %q, %v", token, err)
	}
	for label, r := range map[string]reply{
		"no answer": {hangUp: true},
		"a 503":     {status: http.StatusServiceUnavailable, body: `{"error":"temporarily_unavailable","message":"scripted"}`, retryAfter: 1},
		"a 409":     failure(http.StatusConflict, v1alpha1.ErrAlreadyClaimed),
	} {
		s := newScene(t, c)
		s.d.then(route, r)
		s.d.otherwise(route, reply{status: http.StatusOK, body: `{"token":"repeated"}`})
		if err := s.drive(func() error { _, err := c.Claim(s.ctx, s.place, id); return err }); err == nil {
			t.Fatalf("CLI-6: a claim met by %s fails", label)
		}
		for range 20 {
			s.clk.Advance(time.Hour)
			time.Sleep(tick)
		}
		if sent := s.d.sent(route); len(sent) != 1 {
			t.Fatalf("CLI-6: a claim met by %s is not repeated, yet %d were sent", label, len(sent))
		}
	}
}

// The suite's login session, and the routes a sign-in takes.
const (
	sessionID    = "9d3e1f2a-5b6c-4d7e-8f90-a1b2c3d4e5f6"
	sessionStart = "POST " + v1alpha1.Prefix + "/logins/claude-code/session"
	sessionCode  = "POST " + v1alpha1.Prefix + "/logins/claude-code/session/code"
	signInURL    = "https://login.example/authorize?state=suite"
)

// servedRelease is discovery of release.
func servedRelease(release string) reply {
	return reply{status: http.StatusOK, body: `{"versions":[{"version":"v1alpha1","specRelease":"` + release + `"}],"daemon":{"version":"suite"},"declaration":{"versions":[]}}`}
}

// loginReply is a login's answer, with status, carrying a session in state at address.
func loginReply(status int, state, address string) reply {
	url := ""
	if address != "" {
		url = `,"url":"` + address + `"`
	}
	return reply{status: status, body: `{"harness":"claude-code","state":"missing","session":{"id":"` + sessionID + `","state":"` + state + `"` + url +
		`,"createdAt":"2026-12-06T00:00:00Z","updatedAt":"2026-12-06T00:00:00Z"}}`}
}

// signer is the client c as a Login, or skips the case where c signs in to no harness.
func signer(t *testing.T, c Client) Login {
	t.Helper()
	login, ok := c.(Login)
	if !ok {
		t.Skip("the client signs in to no harness")
	}
	return login
}

// person is a person who pastes code, and the addresses they were shown.
type person struct {
	mu     sync.Mutex
	opened []string
	asked  int
	code   string
}

func (p *person) Person() Person {
	return Person{
		Open: func(url string) error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.opened = append(p.opened, url)
			return nil
		},
		Code: func(context.Context) (string, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.asked++
			return p.code, nil
		},
	}
}

// signIn runs the client's sign-in to claude-code in s, as p.
func (s *scene) signIn(login Login, p *person) error {
	s.t.Helper()
	return s.drive(func() error {
		_, err := login.SignIn(s.ctx, s.place, "claude-code", p.Person())
		return err
	})
}

func signsInFrom040(t *testing.T, c Client) {
	login := signer(t, c)
	for _, release := range []string{"0.3.0", "0.1.0"} {
		s := newScene(t, c)
		s.d.otherwise(versions, servedRelease(release))
		s.d.otherwise(sessionStart, loginReply(http.StatusCreated, v1alpha1.SessionWaitingForCode, signInURL))
		if err := s.signIn(login, &person{code: "pasted"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("VER-3: a sign-in at a daemon of %s, before logins, is unsupported, not %v", release, err)
		}
		if sent := s.d.sent(sessionStart); len(sent) > 0 {
			t.Fatalf("VER-3: a sign-in at a daemon of %s starts no session, yet %d were sent", release, len(sent))
		}
	}
	// Control: at a daemon of 0.4.0, the sign-in runs.
	s := newScene(t, c)
	s.d.otherwise(versions, servedRelease("0.4.0"))
	s.d.then(sessionStart, loginReply(http.StatusCreated, v1alpha1.SessionWaitingForCode, signInURL))
	s.d.then(sessionCode, loginReply(http.StatusOK, v1alpha1.SessionSucceeded, ""))
	if err := s.signIn(login, &person{code: "pasted"}); err != nil {
		t.Fatalf("a sign-in whose session succeeded succeeds: %v", err)
	}
}

func opensHTTPSAlone(t *testing.T, c Client) {
	login := signer(t, c)
	for _, address := range []string{"http://login.example/authorize", "file:///etc/passwd", "javascript:alert(1)", "https:///no-host"} {
		s := newScene(t, c)
		s.d.otherwise(versions, servedRelease("0.4.0"))
		s.d.then(sessionStart, loginReply(http.StatusCreated, v1alpha1.SessionWaitingForCode, address))
		s.d.otherwise(sessionCode, loginReply(http.StatusOK, v1alpha1.SessionSucceeded, ""))
		p := &person{code: "pasted"}
		if err := s.signIn(login, p); err == nil {
			t.Fatalf("CLI-9: a sign-in whose session answered %s fails", address)
		}
		if len(p.opened) > 0 || p.asked > 0 {
			t.Fatalf("CLI-9: the person is shown %q alone, yet was shown %v and asked for a code %d times", address, p.opened, p.asked)
		}
	}
	// Control: an https url is handed to the person as the daemon answered it, and their code sent with
	// the session's id.
	s := newScene(t, c)
	s.d.otherwise(versions, servedRelease("0.4.0"))
	s.d.then(sessionStart, loginReply(http.StatusCreated, v1alpha1.SessionWaitingForCode, signInURL))
	s.d.then(sessionCode, loginReply(http.StatusOK, v1alpha1.SessionSucceeded, ""))
	p := &person{code: "pasted#code"}
	if err := s.signIn(login, p); err != nil {
		t.Fatalf("a sign-in whose session succeeded succeeds: %v", err)
	}
	if len(p.opened) != 1 || p.opened[0] != signInURL {
		t.Fatalf("CLI-9: the person is shown the session's url, not %v", p.opened)
	}
	var body v1alpha1.LoginCode
	if sent := s.d.sent(sessionCode); len(sent) != 1 || json.Unmarshal([]byte(sent[0].body), &body) != nil || body != (v1alpha1.LoginCode{ID: sessionID, Code: "pasted#code"}) {
		t.Fatalf("LOGIN-6: the code is sent once, naming the session: %+v", sent)
	}
}

func neverRepeatsACode(t *testing.T, c Client) {
	login := signer(t, c)
	for label, r := range map[string]reply{
		"no answer":    {hangUp: true},
		"a 503":        {status: http.StatusServiceUnavailable, body: `{"error":"temporarily_unavailable","message":"scripted"}`, retryAfter: 1},
		"a 409":        failure(http.StatusConflict, v1alpha1.ErrLoginNotWaiting),
		"a failed one": loginReply(http.StatusOK, v1alpha1.SessionFailed, ""),
	} {
		s := newScene(t, c)
		s.d.otherwise(versions, servedRelease("0.4.0"))
		s.d.then(sessionStart, loginReply(http.StatusCreated, v1alpha1.SessionWaitingForCode, signInURL))
		s.d.then(sessionCode, r)
		s.d.otherwise(sessionCode, loginReply(http.StatusOK, v1alpha1.SessionSucceeded, ""))
		p := &person{code: "pasted"}
		if err := s.signIn(login, p); err == nil {
			t.Fatalf("CLI-10: a code met by %s fails the sign-in", label)
		}
		for range 20 {
			s.clk.Advance(time.Hour)
			time.Sleep(tick)
		}
		if sent := s.d.sent(sessionCode); len(sent) != 1 {
			t.Fatalf("CLI-10: a code met by %s is not repeated, yet %d were sent", label, len(sent))
		}
		if p.asked != 1 {
			t.Fatalf("CLI-10: the person is asked for one code, yet was asked %d times", p.asked)
		}
	}
}
