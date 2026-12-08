package reference

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// LoginHarness is the one harness the reference place keeps a login for (LOGIN-1).
const LoginHarness = "claude-code"

// login is a harness's login with the reference's stand-in for the harness's own login: what its
// check finds, the address its next session prints, and the code its current session takes. The code
// lives here alone (LOGIN-7).
type login struct {
	v1alpha1.Login
	nextURL string
	code    string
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

// endSessionLocked ends l's running session in state, dropping its code and its address.
func (s *Server) endSessionLocked(l *login, state, message string) {
	l.code = ""
	l.Session.State, l.Session.Message, l.Session.UpdatedAt = state, message, s.now()
	l.Session.URL, l.Session.ExpiresAt = "", nil
	s.changed(v1alpha1.ChangeLogin, l.Harness)
}

// ageLoginsLocked expires a session that waited for its code past its expiresAt (LOGIN-8).
func (s *Server) ageLoginsLocked() {
	now := s.now()
	for _, l := range s.logins {
		if l.Session != nil && l.Session.State == v1alpha1.SessionWaitingForCode && !now.Before(*l.Session.ExpiresAt) {
			s.endSessionLocked(l, v1alpha1.SessionExpired, "no code came within 10 minutes")
		}
	}
}

func (s *Server) loginsLocked() []v1alpha1.Login {
	s.ageLoginsLocked()
	logins := make([]v1alpha1.Login, 0, len(s.logins))
	for _, l := range s.logins {
		logins = append(logins, l.Login)
	}
	slices.SortFunc(logins, func(a, b v1alpha1.Login) int { return strings.Compare(a.Harness, b.Harness) })
	return logins
}

// loginLocked is the login of the request's harness, or false after answering 404 (LOGIN-1).
func (s *Server) loginLocked(w http.ResponseWriter, r *http.Request) (*login, bool) {
	s.ageLoginsLocked()
	l, ok := s.logins[r.PathValue("harness")]
	if !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "the place keeps no login for this harness")
	}
	return l, ok
}

func (s *Server) listLogins(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Login]{Items: s.loginsLocked()})
}

func (s *Server) getLogin(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.loginLocked(w, r); ok {
		answer(w, http.StatusOK, l.Login)
	}
}

// httpsURL says whether address is one a session may answer: an absolute https URL of at most
// MaxLoginURL bytes (LOGIN-5).
func httpsURL(address string) bool {
	u, err := url.Parse(address)
	return err == nil && len(address) <= v1alpha1.MaxLoginURL && u.Scheme == "https" && u.Host != ""
}

// startSession starts a session of the stand-in harness, which prints its address at once (LOGIN-4,
// LOGIN-5).
func (s *Server) startSession(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.loginLocked(w, r)
	if !ok {
		return
	}
	if active(l.Session) {
		fail(w, http.StatusConflict, v1alpha1.ErrLoginInProgress, "a session of this harness is "+l.Session.State)
		return
	}
	now := s.now()
	l.Session = &v1alpha1.LoginSession{ID: newUUID(), State: v1alpha1.SessionStarting, CreatedAt: now, UpdatedAt: now}
	address := cmp.Or(l.nextURL, "https://login.example/authorize?state="+randomHex(8))
	l.nextURL = ""
	if !httpsURL(address) {
		s.endSessionLocked(l, v1alpha1.SessionFailed, "the harness's login printed no https address")
		answer(w, http.StatusCreated, l.Login)
		return
	}
	expires := now.Add(v1alpha1.CodeWait)
	l.code = randomHex(16)
	l.Session.State, l.Session.URL, l.Session.ExpiresAt = v1alpha1.SessionWaitingForCode, address, &expires
	s.changed(v1alpha1.ChangeLogin, l.Harness)
	answer(w, http.StatusCreated, l.Login)
}

// answerCode hands the stand-in harness the code of its current session, once (LOGIN-6). A refused
// code leaves the login as it was (LOGIN-4).
func (s *Server) answerCode(w http.ResponseWriter, r *http.Request) {
	var body v1alpha1.LoginCode
	if err := decode(r, &body); err != nil {
		failWith(w, err)
		return
	}
	if body.Code == "" || len(body.Code) > v1alpha1.MaxLoginCode || strings.ContainsAny(body.Code, "\r\n") {
		fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "a code is one line of 1 to 1024 bytes")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.loginLocked(w, r)
	if !ok {
		return
	}
	if l.Session == nil || l.Session.ID != body.ID || l.Session.State != v1alpha1.SessionWaitingForCode {
		fail(w, http.StatusConflict, v1alpha1.ErrLoginNotWaiting, "no session of this id waits for a code")
		return
	}
	if body.Code != l.code {
		s.endSessionLocked(l, v1alpha1.SessionFailed, "the harness refused the code")
		answer(w, http.StatusOK, l.Login)
		return
	}
	now := s.now()
	l.State, l.Account, l.CheckedAt, l.Message = v1alpha1.LoginLoggedIn, "reference@login.example", &now, ""
	s.endSessionLocked(l, v1alpha1.SessionSucceeded, "")
	answer(w, http.StatusOK, l.Login)
}

// cancelSession ends a running session as cancelled; an ended one is left as it is (LOGIN-8).
func (s *Server) cancelSession(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.loginLocked(w, r)
	switch {
	case !ok:
	case l.Session == nil:
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "this harness has no session")
	default:
		if active(l.Session) {
			s.endSessionLocked(l, v1alpha1.SessionCancelled, "")
		}
		answer(w, http.StatusOK, l.Login)
	}
}

// CheckLogin is a check of harness's login finding state, as the harness itself would report it
// (LOGIN-2). unknown is a check that failed.
func (s *Server) CheckLogin(harness, state string) error {
	switch state {
	case v1alpha1.LoginLoggedIn, v1alpha1.LoginMissing, v1alpha1.LoginExpired, v1alpha1.LoginUnknown:
	default:
		return errors.New("a check finds loggedIn, missing, expired or unknown")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.logins[harness]
	if !ok {
		return errors.New("the place keeps no login for this harness")
	}
	now := s.now()
	l.State, l.CheckedAt, l.Account, l.Message = state, &now, "", ""
	switch state {
	case v1alpha1.LoginLoggedIn:
		l.Account = "reference@login.example"
	case v1alpha1.LoginUnknown:
		l.Message = "the check failed"
	}
	s.changed(v1alpha1.ChangeLogin, harness)
	return nil
}

// SetLoginURL sets the address the stand-in harness prints for harness's next session (LOGIN-5).
func (s *Server) SetLoginURL(harness, address string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.logins[harness]
	if !ok {
		return errors.New("the place keeps no login for this harness")
	}
	l.nextURL = address
	return nil
}

// LoginCode is the code the stand-in harness takes for harness's session waiting for one.
func (s *Server) LoginCode(harness string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageLoginsLocked()
	l, ok := s.logins[harness]
	if !ok || l.Session == nil || l.Session.State != v1alpha1.SessionWaitingForCode {
		return "", errors.New("no session of this harness waits for a code")
	}
	return l.code, nil
}
