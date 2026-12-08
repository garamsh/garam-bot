package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// ReferenceClient is the suite's own client of interface 12: the smallest code that passes the client
// suite, and the reading of the specification a real client is held against.
type ReferenceClient struct{}

var (
	_ Client = ReferenceClient{}
	_ Login  = ReferenceClient{}
)

// The backoff of T-9: from 1 second, doubling to 30.
const (
	firstBackoff = time.Second
	lastBackoff  = 30 * time.Second
)

// answer is one answer of the daemon, or none.
type answer struct {
	status     int
	body       []byte
	retryAfter time.Duration
}

// send makes one request with no body to the socket the environment names (T-2).
func send(ctx context.Context, method, path string, query url.Values) (answer, error) {
	return exchange(ctx, method, path, query, nil)
}

// exchange makes one request to the socket the environment names (T-2), with body as JSON where body
// is not nil. It answers an error where the daemon gave no answer. Each request has a connection of its
// own, closed with its answer, so the transport never repeats a request on a connection the daemon
// closed, and leaves none open.
func exchange(ctx context.Context, method, path string, query url.Values, body []byte) (answer, error) {
	socket := v1alpha1.SocketPath()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	target := "http://daemon" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var content io.Reader
	if body != nil {
		content = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, content)
	if err != nil {
		return answer{}, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return answer{}, fmt.Errorf("reach the daemon at %s: %w", socket, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, v1alpha1.MaxBody))
	if err != nil {
		return answer{}, fmt.Errorf("read the daemon's answer: %w", err)
	}
	a := answer{status: response.StatusCode, body: data}
	if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
		a.retryAfter = time.Duration(seconds) * time.Second
	}
	return a, nil
}

// failure is the error of an answer other than the one expected (T-8).
func (a answer) failure(method, path string) error {
	var body v1alpha1.Error
	_ = json.Unmarshal(a.body, &body)
	return fmt.Errorf("%s %s: %d %s: %s", method, path, a.status, body.Error, body.Message)
}

// Check reads discovery (VER-3).
func (ReferenceClient) Check(ctx context.Context, _ Place) error { return check(ctx, reliesOn) }

// check reads discovery, and answers nil where the daemon serves a release with every feature of
// wanted (VER-3).
func check(ctx context.Context, wanted string) error {
	a, err := send(ctx, http.MethodGet, v1alpha1.VersionsPath, nil)
	if err != nil {
		return err
	}
	if a.status != http.StatusOK {
		return a.failure(http.MethodGet, v1alpha1.VersionsPath)
	}
	var versions v1alpha1.Versions
	if err := json.Unmarshal(a.body, &versions); err != nil {
		return fmt.Errorf("read discovery: %w", err)
	}
	var served []string
	for _, v := range versions.Versions {
		if v.Version != v1alpha1.Version {
			served = append(served, v.Version+" "+v.SpecRelease)
			continue
		}
		if covers(v.SpecRelease, wanted) {
			return nil
		}
		served = append(served, v.Version+" "+v.SpecRelease)
	}
	return fmt.Errorf("%w: it serves [%s], and this client speaks %s %s", ErrUnsupported,
		strings.Join(served, ", "), v1alpha1.Version, wanted)
}

// reliesOn is the release that has every feature ReferenceClient relies on (VER-3), but for its sign-in:
// it uses nothing a later release added. signsInFrom is the release that added logins (LOGIN-1), which
// its sign-in relies on.
const (
	reliesOn    = "0.1.0"
	signsInFrom = "0.4.0"
)

// covers says whether release has every feature of wanted: the same major, and a minor no lower. A
// patch is not compared (VER-3).
func covers(release, wanted string) bool {
	major, minor, ok := majorMinor(release)
	wantMajor, wantMinor, wantOK := majorMinor(wanted)
	return ok && wantOK && major == wantMajor && minor >= wantMinor
}

func majorMinor(release string) (int, int, bool) {
	parts := strings.Split(release, ".")
	if len(parts) != 3 {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// view is the reference client's view of the place.
type view struct {
	mu      sync.Mutex
	place   v1alpha1.Place
	objects map[string]v1alpha1.Entry
}

func (v *view) Place() v1alpha1.Place {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.place
}

func (v *view) Objects() map[string]v1alpha1.Entry {
	v.mu.Lock()
	defer v.mu.Unlock()
	objects := make(map[string]v1alpha1.Entry, len(v.objects))
	for k, e := range v.objects {
		objects[k] = e
	}
	return objects
}

// Watch follows the place: discovery, then state, then changes from its cursor (WATCH-1, WATCH-4).
func (c ReferenceClient) Watch(ctx context.Context, place Place) (View, error) {
	v := &view{objects: map[string]v1alpha1.Entry{}}
	go c.follow(ctx, place, v)
	return v, nil
}

func (c ReferenceClient) follow(ctx context.Context, place Place, v *view) {
	backoff := firstBackoff
	// wait is the wait after a failure (T-9): a Retry-After where the daemon gave one with 429 or 503,
	// otherwise the backoff, which doubles.
	wait := func(a answer) error {
		if a.retryAfter > 0 && (a.status == http.StatusTooManyRequests || a.status == http.StatusServiceUnavailable) {
			return place.Sleep(ctx, a.retryAfter)
		}
		d := backoff
		backoff = min(2*backoff, lastBackoff)
		return place.Sleep(ctx, d)
	}
	discovered, cursor := false, ""
	for ctx.Err() == nil {
		if !discovered {
			if err := c.Check(ctx, place); err != nil {
				if wait(answer{}) != nil {
					return
				}
				continue
			}
			discovered = true
		}
		if cursor == "" {
			path := v1alpha1.Prefix + "/state"
			a, err := send(ctx, http.MethodGet, path, nil)
			var state v1alpha1.State
			if err != nil || a.status != http.StatusOK || json.Unmarshal(a.body, &state) != nil {
				if wait(a) != nil {
					return
				}
				continue
			}
			v.reset(state)
			cursor, backoff = state.Cursor, firstBackoff
			continue
		}
		path := v1alpha1.Prefix + "/changes"
		a, err := send(ctx, http.MethodGet, path, url.Values{"after": {cursor}})
		var changes v1alpha1.Changes
		switch {
		case err == nil && a.status == http.StatusGone:
			// CLI-3: the cursor is never sent again; the state is read again.
			cursor = ""
		case err == nil && a.status == http.StatusOK && json.Unmarshal(a.body, &changes) == nil:
			// CLI-4: the next request goes at once.
			v.apply(changes.Changes)
			cursor, backoff = changes.Cursor, firstBackoff
		default:
			if wait(a) != nil {
				return
			}
		}
	}
}

// reset replaces the view with state.
func (v *view) reset(state v1alpha1.State) {
	objects := make(map[string]v1alpha1.Entry, len(state.Objects))
	for _, e := range state.Objects {
		if key, ok := keyOf(e); ok {
			objects[key] = normaliseEntry(e)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.place, v.objects = normalise(state.Place), objects
}

// apply applies changes, skipping a type it does not hold (CLI-2).
func (v *view) apply(changes []v1alpha1.Change) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, change := range changes {
		switch change.Type {
		case v1alpha1.ChangePlace:
			var p v1alpha1.Place
			if !change.Deleted && json.Unmarshal(change.Value, &p) == nil {
				v.place = normalise(p)
			}
		case v1alpha1.ChangeObject:
			var e v1alpha1.Entry
			switch {
			case change.Deleted:
				delete(v.objects, change.Key)
			case json.Unmarshal(change.Value, &e) == nil:
				v.objects[change.Key] = normaliseEntry(e)
			}
		}
	}
}

// keyOf is an entry's key, "<kind>/<name>".
func keyOf(e v1alpha1.Entry) (string, bool) {
	var object struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if json.Unmarshal(e.Object, &object) != nil || object.Kind == "" || object.Metadata.Name == "" {
		return "", false
	}
	return object.Kind + "/" + object.Metadata.Name, true
}

// unknown is how the reference client reads an open enumeration's value it does not know (VER-5).
const unknown = "unknown"

func normalise(p v1alpha1.Place) v1alpha1.Place {
	switch p.Kind {
	case v1alpha1.PlacePC, v1alpha1.PlaceNaruHost:
	default:
		p.Kind = unknown
	}
	switch p.Host.State {
	case v1alpha1.HostStarting, v1alpha1.HostRunning, v1alpha1.HostStopped, v1alpha1.HostFailed:
	default:
		p.Host.State = unknown
	}
	return p
}

// normaliseEntry reads an open enumeration's unknown value as unknown (VER-5).
func normaliseEntry(e v1alpha1.Entry) v1alpha1.Entry {
	switch e.AuthKind {
	case "", v1alpha1.AuthKindSubscription, v1alpha1.AuthKindAPIKey:
	default:
		e.AuthKind = unknown
	}
	return e
}

// Claim claims the registration id once, and never again whatever the answer (CLI-6).
func (c ReferenceClient) Claim(ctx context.Context, place Place, id string) (string, error) {
	if err := c.Check(ctx, place); err != nil {
		return "", err
	}
	path := v1alpha1.Prefix + "/registrations/" + url.PathEscape(id) + "/claim"
	a, err := send(ctx, http.MethodPost, path, nil)
	if err != nil {
		return "", err
	}
	if a.status != http.StatusOK {
		return "", a.failure(http.MethodPost, path)
	}
	var claimed v1alpha1.Claimed
	if err := json.Unmarshal(a.body, &claimed); err != nil || claimed.Token == "" {
		return "", errors.Join(errors.New("the claim's answer holds no token"), err)
	}
	return claimed.Token, nil
}

// Delete deletes kind/name, naming owner (CLI-5).
func (c ReferenceClient) Delete(ctx context.Context, place Place, owner, kind, name string) error {
	if err := c.Check(ctx, place); err != nil {
		return err
	}
	path := v1alpha1.Prefix + "/objects/" + url.PathEscape(kind) + "/" + url.PathEscape(name)
	a, err := send(ctx, http.MethodDelete, path, url.Values{"owner": {owner}})
	if err != nil {
		return err
	}
	if a.status != http.StatusNoContent {
		return a.failure(http.MethodDelete, path)
	}
	return nil
}

// SignIn signs the place in to harness: it starts a session, hands person its url where the url is an
// https address (CLI-9), and sends person's code once, whatever the answer (CLI-10).
func (ReferenceClient) SignIn(ctx context.Context, _ Place, harness string, person Person) (v1alpha1.LoginSession, error) {
	if err := check(ctx, signsInFrom); err != nil {
		return v1alpha1.LoginSession{}, err
	}
	path := v1alpha1.Prefix + "/logins/" + url.PathEscape(harness) + "/session"
	a, err := send(ctx, http.MethodPost, path, nil)
	if err != nil {
		return v1alpha1.LoginSession{}, err
	}
	if a.status != http.StatusCreated {
		return v1alpha1.LoginSession{}, a.failure(http.MethodPost, path)
	}
	session, err := sessionOf(a)
	if err != nil {
		return session, err
	}
	if session.State != v1alpha1.SessionWaitingForCode {
		return session, fmt.Errorf("the login session is %s: %s", session.State, session.Message)
	}
	if !isHTTPS(session.URL) {
		return session, errors.New("the login session's url is not an https address")
	}
	if err := person.Open(session.URL); err != nil {
		return session, err
	}
	code, err := person.Code(ctx)
	if err != nil {
		return session, err
	}
	body, err := json.Marshal(v1alpha1.LoginCode{ID: session.ID, Code: code})
	if err != nil {
		return session, err
	}
	a, err = exchange(ctx, http.MethodPost, path+"/code", nil, body)
	if err != nil {
		return session, err
	}
	if a.status != http.StatusOK {
		return session, a.failure(http.MethodPost, path+"/code")
	}
	if session, err = sessionOf(a); err != nil {
		return session, err
	}
	if session.State != v1alpha1.SessionSucceeded {
		return session, fmt.Errorf("the login session is %s: %s", session.State, session.Message)
	}
	return session, nil
}

// sessionOf is the session a login's answer carries.
func sessionOf(a answer) (v1alpha1.LoginSession, error) {
	var login v1alpha1.Login
	if err := json.Unmarshal(a.body, &login); err != nil || login.Session == nil {
		return v1alpha1.LoginSession{}, errors.Join(errors.New("the answer holds no login session"), err)
	}
	return *login.Session, nil
}

// isHTTPS says whether address is an absolute https URL (CLI-9).
func isHTTPS(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Host != ""
}
