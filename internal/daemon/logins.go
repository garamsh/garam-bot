package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
)

// LoginHarness is one harness whose login the place keeps (LOGIN-1): a check of the place's store, the
// harness's minimal authenticated call with the store's token, and the harness's own sign-in run
// (LOGIN-2, LOGIN-4). The daemon injects the real one, which runs the harness in its image (ADR 0058);
// the conformance fixture injects a stand-in.
type LoginHarness interface {
	// Harness is the harness's name, as interface 2 names it, such as "claude-code".
	Harness() string
	// Check reads the place's store alone, with no network and no use of the account: whether it
	// holds a token of the harness's shape, and the token's digest (LOGIN-2). Its Verdict is
	// VerdictNone. An error means the check failed.
	Check(ctx context.Context) (LoginFinding, error)
	// Verify makes one minimal authenticated call of the harness with the store's token and reports
	// what the provider answered (LOGIN-2). An error means the call could not be made.
	Verify(ctx context.Context) (LoginFinding, error)
	// SignIn starts the harness's own login and answers the address the harness printed (LOGIN-4,
	// LOGIN-5). An error means no session started.
	SignIn(ctx context.Context) (LoginSignIn, error)
}

// LoginSignIn is one running sign-in (LOGIN-4).
type LoginSignIn interface {
	// URL is the address the harness printed (LOGIN-5).
	URL() string
	// Code hands the harness the code the person pasted, verifies the token the harness prints with
	// the harness's authenticated call and writes it to the place's store, answering the token's
	// digest (LOGIN-4, LOGIN-6). An error leaves the store as it was; its text is display text that
	// carries no part of the harness's output (LOGIN-7).
	Code(code string) (digest string, err error)
	// End ends the run and answers true, leaving the store as it was, unless the run has begun
	// writing the store: then it answers false, and the session ends as the write does (LOGIN-8).
	End() bool
}

// LoginToken is what the place's store holds (LOGIN-2).
type LoginToken int

const (
	// TokenNone is a store that holds no token.
	TokenNone LoginToken = iota
	// TokenMalformed is a store whose token is not of the harness's shape.
	TokenMalformed
	// TokenPresent is a store that holds a token of the harness's shape.
	TokenPresent
)

// LoginVerdict is what the harness's authenticated call found of a token (LOGIN-2).
type LoginVerdict int

const (
	// VerdictNone is a finding no call was made for.
	VerdictNone LoginVerdict = iota
	// VerdictVerified is a call the provider answered.
	VerdictVerified
	// VerdictRefused is a call the provider refused the token for.
	VerdictRefused
	// VerdictInconclusive is a call that reached no verdict, as one that could not reach the provider.
	VerdictInconclusive
)

// LoginFinding is what a check or a verification found of the place's store (LOGIN-2). It carries no
// part of the token: Digest is the token's SHA-256, which tells one token from another.
type LoginFinding struct {
	Token   LoginToken
	Digest  string
	Verdict LoginVerdict
}

// VerifyEvery is the longest a signed-in login goes without an authenticated call of the harness
// (LOGIN-2): a call uses the owner's subscription, so it is made seldom.
const VerifyEvery = 12 * time.Hour

// failedTaskVerifyGap is the shortest time between two verifications a subscription Bot's failed task
// asks for (LOGIN-2).
const failedTaskVerifyGap = 10 * time.Minute

// login is one harness's login at the place (LOGIN-1). The credential is never here: it stays in the
// place's store, which the daemon reaches only through the harness's own runs (LOGIN-7, ADR 0058).
type login struct {
	v1alpha1.Login
	// harness is the harness's own check and sign-in (LOGIN-2, LOGIN-4).
	harness LoginHarness
	// run is the running sign-in, nil when none runs (LOGIN-4).
	run LoginSignIn
	// decided is the digest of the token the last verification reached a verdict on, and decidedAt
	// when: a check that finds another token in the store has it verified (LOGIN-2).
	decided   string
	decidedAt time.Time
	// verifiedAt is when the store's token was last verified, zero when it was not since the start.
	verifiedAt time.Time
	// verifyDue has the next tick verify the login; lastVerify is when the last verification ran.
	verifyDue  bool
	lastVerify time.Time
}

// active says whether a session still runs: starting, waiting for its code or verifying it (LOGIN-4).
func active(session *v1alpha1.LoginSession) bool {
	if session == nil {
		return false
	}
	switch session.State {
	case v1alpha1.SessionStarting, v1alpha1.SessionWaitingForCode, v1alpha1.SessionVerifying:
		return true
	}
	return false
}

// loginLocked is the login of a harness, or ErrNotFound (LOGIN-1). s.mu is held.
func (s *service) loginLocked(harness string) (*login, error) {
	s.ageLoginsLocked()
	l, ok := s.logins[harness]
	if !ok {
		return nil, fmt.Errorf("%w: the place keeps no login for harness %s", ErrNotFound, harness)
	}
	return l, nil
}

// Logins lists the place's logins, sorted by harness (LOGIN-1).
func (s *service) Logins() []v1alpha1.Login {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageLoginsLocked()
	logins := make([]v1alpha1.Login, 0, len(s.logins))
	for _, name := range slices.Sorted(maps.Keys(s.logins)) {
		logins = append(logins, s.logins[name].Login)
	}
	return logins
}

// Login is one login (LOGIN-1).
func (s *service) Login(harness string) (v1alpha1.Login, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loginLocked(harness)
	if err != nil {
		return v1alpha1.Login{}, err
	}
	return l.Login, nil
}

// endSessionLocked ends l's running session in state, dropping its address and its run (LOGIN-8).
// s.mu is held.
func (s *service) endSessionLocked(l *login, state, message string) {
	if l.run != nil {
		l.run.End()
		l.run = nil
	}
	if l.Session == nil {
		return
	}
	l.Session.State, l.Session.Message, l.Session.UpdatedAt = state, message, s.clock()
	l.Session.URL, l.Session.ExpiresAt = "", nil
	// A session that ends is followed by a check (LOGIN-2): the login is due at the next tick.
	l.CheckedAt = nil
	s.changed(v1alpha1.ChangeLogin, l.Harness)
}

// ageLoginsLocked expires a session that waited for its code past its expiresAt, ending its run
// (LOGIN-8). s.mu is held.
func (s *service) ageLoginsLocked() {
	now := s.clock()
	for _, l := range s.logins {
		if l.Session != nil && l.Session.State == v1alpha1.SessionWaitingForCode &&
			l.Session.ExpiresAt != nil && !now.Before(*l.Session.ExpiresAt) {
			s.endSessionLocked(l, v1alpha1.SessionExpired, "no code came within 10 minutes")
		}
	}
}

// StartLogin starts a session of a harness's login and answers the login with its new session
// (LOGIN-4). It holds the answer up to SessionHeld for the session to leave starting, and answers it
// still starting past that; the watch carries the rest.
func (s *service) StartLogin(ctx context.Context, harness string) (v1alpha1.Login, error) {
	s.mu.Lock()
	l, err := s.loginLocked(harness)
	if err != nil {
		s.mu.Unlock()
		return v1alpha1.Login{}, err
	}
	if active(l.Session) {
		state := l.Session.State
		s.mu.Unlock()
		return v1alpha1.Login{}, fmt.Errorf("%w: a session of this harness is %s", ErrLoginInProgress, state)
	}
	now := s.clock()
	session := &v1alpha1.LoginSession{ID: newUUID(), State: v1alpha1.SessionStarting, CreatedAt: now, UpdatedAt: now}
	l.Session, l.run = session, nil
	check := l.harness
	s.changed(v1alpha1.ChangeLogin, harness)
	s.mu.Unlock()

	// The run outlives the request that started it: a client that disconnects, or an address that
	// takes longer than the hold, leaves the session to the watch (LOGIN-4).
	runCtx := context.WithoutCancel(ctx)
	updated := make(chan struct{})
	go func() {
		defer close(updated)
		s.loginRun.Lock()
		run, err := check.SignIn(runCtx)
		s.loginRun.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		if l.Session != session || l.Session.State != v1alpha1.SessionStarting {
			// The session ended or was replaced while the run started: end what it made.
			if run != nil {
				run.End()
			}
			return
		}
		if err != nil {
			s.endSessionLocked(l, v1alpha1.SessionFailed, "the harness's login printed no address")
			return
		}
		address := run.URL()
		if !httpsURL(address) {
			run.End()
			s.endSessionLocked(l, v1alpha1.SessionFailed, "the harness's login printed no https address")
			return
		}
		expires := s.clock().Add(v1alpha1.CodeWait)
		l.run = run
		l.Session.State, l.Session.URL, l.Session.ExpiresAt = v1alpha1.SessionWaitingForCode, address, &expires
		l.Session.UpdatedAt = s.clock()
		s.changed(v1alpha1.ChangeLogin, harness)
	}()
	select {
	case <-updated:
	case <-time.After(v1alpha1.SessionHeld):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return l.Login, nil
}

// AnswerLoginCode hands a session the code the person pasted, once (LOGIN-6). It holds the answer up
// to SessionHeld while the session verifies, and answers it still verifying past that.
func (s *service) AnswerLoginCode(ctx context.Context, harness, id, code string) (v1alpha1.Login, error) {
	if code == "" || len(code) > v1alpha1.MaxLoginCode || strings.ContainsAny(code, "\r\n") {
		return v1alpha1.Login{}, fmt.Errorf("%w: a code is one line of 1 to 1024 bytes", ErrInvalidRequest)
	}
	s.mu.Lock()
	l, err := s.loginLocked(harness)
	if err != nil {
		s.mu.Unlock()
		return v1alpha1.Login{}, err
	}
	if l.Session == nil || l.Session.ID != id || l.Session.State != v1alpha1.SessionWaitingForCode {
		s.mu.Unlock()
		return v1alpha1.Login{}, fmt.Errorf("%w: no session of this id waits for a code", ErrLoginNotWaiting)
	}
	run := l.run
	l.Session.State, l.Session.UpdatedAt = v1alpha1.SessionVerifying, s.clock()
	s.changed(v1alpha1.ChangeLogin, harness)
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.loginRun.Lock()
		digest, err := run.Code(code)
		s.loginRun.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		if err == nil {
			// The store holds the new token, verified by the harness's own call (LOGIN-4), whatever
			// became of the session meanwhile.
			s.verifiedLocked(l, digest, s.clock())
			s.refreshLoginBotsLocked(harness)
		}
		if l.Session == nil || l.Session.State != v1alpha1.SessionVerifying {
			// The session was cancelled or expired while the harness took the code.
			return
		}
		if err != nil {
			s.endSessionLocked(l, v1alpha1.SessionFailed, err.Error())
			return
		}
		s.endSessionLocked(l, v1alpha1.SessionSucceeded, "")
	}()
	select {
	case <-done:
	case <-time.After(v1alpha1.SessionHeld):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return l.Login, nil
}

// CancelLogin ends a running session as cancelled, and leaves an ended one as it is (LOGIN-8).
func (s *service) CancelLogin(harness string) (v1alpha1.Login, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loginLocked(harness)
	if err != nil {
		return v1alpha1.Login{}, err
	}
	if l.Session == nil {
		return v1alpha1.Login{}, fmt.Errorf("%w: this harness has no session", ErrNotFound)
	}
	if active(l.Session) {
		if l.Session.State == v1alpha1.SessionVerifying && l.run != nil && !l.run.End() {
			// The run has begun writing the store, which a cancel no longer stops: the session ends
			// as the write does (LOGIN-8).
			return l.Login, nil
		}
		s.endSessionLocked(l, v1alpha1.SessionCancelled, "")
	}
	return l.Login, nil
}

// LoginOwners are the uids the place names as its login's (T-5).
func (s *service) LoginOwners() []int { return s.opts.LoginOwners }

// SetLoginState records a login's state as a verification would (LOGIN-2). The conformance fixture
// drives it, since it keeps a stand-in for the harness.
func (s *service) SetLoginState(harness, state, account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loginLocked(harness)
	if err != nil {
		return err
	}
	now := s.clock()
	l.State, l.CheckedAt, l.Account, l.Message = state, &now, account, ""
	s.changed(v1alpha1.ChangeLogin, harness)
	s.refreshLoginBotsLocked(harness)
	return nil
}

// refreshLoginBotsLocked writes the Available condition of each Bot whose harness's login now
// decides it (DMN-2, garam-bot#1449). s.mu is held.
func (s *service) refreshLoginBotsLocked(harness string) {
	for _, o := range s.objects {
		if bot, ok := o.value.(*declaration.Bot); ok && bot.Spec.Agent.Harness == harness {
			s.refreshLocked(o)
		}
	}
}

// verifiedLocked records a verification that the store's token, of digest, works (LOGIN-2). s.mu is
// held.
func (s *service) verifiedLocked(l *login, digest string, now time.Time) {
	l.decided, l.decidedAt, l.verifiedAt, l.lastVerify, l.verifyDue = digest, now, now, now, false
	l.State, l.CheckedAt = v1alpha1.LoginLoggedIn, &now
	l.Message = "verified by a call of the harness at " + now.Format(time.RFC3339)
	s.changed(v1alpha1.ChangeLogin, l.Harness)
}

// sinceVerified is a message's tail naming the last verification, empty where there was none.
func (l *login) sinceVerified() string {
	if l.verifiedAt.IsZero() {
		return ""
	}
	return "; last verified at " + l.verifiedAt.Format(time.RFC3339)
}

// verifyLogin makes the harness's authenticated call with the store's token and records what it found
// (LOGIN-2). A call that reaches no verdict leaves the state as the last one found it.
func (s *service) verifyLogin(ctx context.Context, l *login) {
	s.loginRun.Lock()
	finding, err := l.harness.Verify(ctx)
	s.loginRun.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.logins[l.Harness]; !ok {
		return
	}
	now := s.clock()
	l.lastVerify, l.verifyDue, l.CheckedAt = now, false, &now
	switch {
	case err == nil && finding.Token == TokenNone:
		s.storeEmptyLocked(l, "the store holds no token")
	case err == nil && finding.Token == TokenMalformed:
		s.storeEmptyLocked(l, "the store's token is not of the harness's shape: sign in again")
	case err == nil && finding.Verdict == VerdictVerified:
		s.verifiedLocked(l, finding.Digest, now)
	case err == nil && finding.Verdict == VerdictRefused:
		l.decided, l.decidedAt = finding.Digest, now
		l.State = v1alpha1.LoginExpired
		l.Message = "the harness's provider refused the store's token at " + now.Format(time.RFC3339) + ": sign in again"
	default:
		// No verdict: the state stays what the last verdict found, unknown where there was none
		// since the start.
		l.Message = "the verification at " + now.Format(time.RFC3339) + " reached no verdict" + l.sinceVerified()
	}
	s.changed(v1alpha1.ChangeLogin, l.Harness)
	s.refreshLoginBotsLocked(l.Harness)
}

// storeEmptyLocked records a store that holds no usable token (LOGIN-2). s.mu is held.
func (s *service) storeEmptyLocked(l *login, message string) {
	l.decided, l.decidedAt, l.verifiedAt = "", time.Time{}, time.Time{}
	l.State, l.Message = v1alpha1.LoginMissing, message
}

// checkLogin reads the store alone and records what it found (LOGIN-2). A token other than the one
// the last verdict was on is verified at the next tick; the same token keeps that verdict, and the
// message says when it was reached.
func (s *service) checkLogin(ctx context.Context, l *login) {
	s.loginRun.Lock()
	finding, err := l.harness.Check(ctx)
	s.loginRun.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.logins[l.Harness]; !ok {
		return
	}
	now := s.clock()
	l.CheckedAt = &now
	switch {
	case err != nil:
		l.State, l.Message = v1alpha1.LoginUnknown, "the check of the store failed"+l.sinceVerified()
	case finding.Token == TokenNone:
		s.storeEmptyLocked(l, "the store holds no token")
	case finding.Token == TokenMalformed:
		s.storeEmptyLocked(l, "the store's token is not of the harness's shape: sign in again")
	case finding.Digest != l.decided:
		// Another token, or one no verdict was reached on: verified at the next tick.
		l.verifyDue = true
	case l.State == v1alpha1.LoginLoggedIn:
		l.Message = "verified by a call of the harness at " + l.verifiedAt.Format(time.RFC3339) +
			"; the store holds the same token, checked at " + now.Format(time.RFC3339)
	}
	s.changed(v1alpha1.ChangeLogin, l.Harness)
	s.refreshLoginBotsLocked(l.Harness)
}

// verifyDueLocked says whether a login's verification is due: asked for, never made since the start,
// or VerifyEvery after the last verdict that signed it in, tried again every CheckEvery while a
// verification reaches none (LOGIN-2). s.mu is held.
func (s *service) verifyDueLocked(l *login, now time.Time) bool {
	return l.verifyDue || l.lastVerify.IsZero() ||
		(l.State == v1alpha1.LoginLoggedIn && now.Sub(l.decidedAt) >= VerifyEvery && now.Sub(l.lastVerify) >= v1alpha1.CheckEvery)
}

// verifyAfterFailedTaskLocked asks for a verification of the login a subscription Bot uses, after
// one of its tasks failed: the token may have stopped working (LOGIN-2). It asks at most once every
// failedTaskVerifyGap, so a Bot that keeps failing does not keep spending the subscription. s.mu is
// held.
func (s *service) verifyAfterFailedTaskLocked(bot *declaration.Bot) {
	l, ok := s.logins[bot.Spec.Agent.Harness]
	if !ok || l.State != v1alpha1.LoginLoggedIn {
		return
	}
	if s.clock().Sub(l.lastVerify) >= failedTaskVerifyGap {
		l.verifyDue = true
	}
}

// checkLogins runs the due verifications and checks, one at a time (DMN-8). It runs them off the
// lock, since each reaches the harness's image.
func (s *service) checkLogins(ctx context.Context) {
	s.mu.Lock()
	now := s.clock()
	var verify, check []*login
	for _, l := range s.logins {
		switch {
		case s.verifyDueLocked(l, now):
			verify = append(verify, l)
		case l.CheckedAt == nil || now.Sub(*l.CheckedAt) >= v1alpha1.CheckEvery:
			check = append(check, l)
		}
	}
	s.mu.Unlock()
	for _, l := range verify {
		if ctx.Err() != nil {
			return
		}
		s.verifyLogin(ctx, l)
	}
	for _, l := range check {
		if ctx.Err() != nil {
			return
		}
		s.checkLogin(ctx, l)
	}
}

// httpsURL says whether address is one a session may answer: an absolute https URL of at most
// MaxLoginURL bytes (LOGIN-5).
func httpsURL(address string) bool {
	u, err := url.Parse(address)
	return err == nil && len(address) <= v1alpha1.MaxLoginURL && u.Scheme == "https" && u.Host != ""
}

// loginBlocksLocked says whether the Bot's model source is missing: the place keeps a login for the
// Bot's harness, and its harness has not signed it in (DMN-2, garam-bot#1449). s.mu is held.
func (s *service) loginBlocksLocked(bot *declaration.Bot) bool {
	l, ok := s.logins[bot.Spec.Agent.Harness]
	return ok && l.State != v1alpha1.LoginLoggedIn
}

// authKindLocked is how a Bot reaches its model (OBJ-9): the place's login where the place keeps a
// login for the Bot's harness, and the model gateway otherwise. s.mu is held.
func (s *service) authKindLocked(bot *declaration.Bot) string {
	if _, ok := s.logins[bot.Spec.Agent.Harness]; ok {
		return v1alpha1.AuthKindSubscription
	}
	return v1alpha1.AuthKindAPIKey
}

// ErrConnectorOwner is a login owner uid that is the garam-connector account's: a controller's
// connector is admitted to the socket but never the login's (T-5, ADR 0058).
var ErrConnectorOwner = errors.New("the garam-connector uid is not a login owner")

// connectorAccount is the account garam's host connector runs as on a packaged PC. It is admitted to
// the socket (ADR 0057), and the daemon refuses it as a login owner (T-5).
const connectorAccount = "garam-connector"

// connectorUIDOf resolves the connector's account to its uid, and false where the host has none. It
// is a variable so a test can name one.
var connectorUIDOf = func() (int, bool) {
	account, err := user.Lookup(connectorAccount)
	if err != nil {
		return 0, false
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return 0, false
	}
	return uid, true
}

// RefuseConnectorLoginOwner refuses a login owner uid that is the connector account's: garam's
// connector is admitted to everything but a login, and the daemon refuses it here (T-5, CLI-11).
func RefuseConnectorLoginOwner(owners []int) error {
	uid, ok := connectorUIDOf()
	if ok && slices.Contains(owners, uid) {
		return fmt.Errorf("%w: uid %d", ErrConnectorOwner, uid)
	}
	return nil
}
