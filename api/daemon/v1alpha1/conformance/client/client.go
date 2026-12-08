// Package client is interface 12's client suite: the cases a client of the daemon's local API must
// pass, each named for the requirement in ../../README.md it tests. A client plugs in as a Client and
// runs the suite with Run. The suite serves it a scripted daemon on a socket of its own, named by
// GARAM_BOT_DAEMON_SOCKET, and a clock of its own, and needs no real daemon.
package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// ErrUnsupported is what a client's error wraps when the daemon serves no release the client speaks
// (VER-3), and only then: a daemon it cannot reach is not unsupported.
var ErrUnsupported = errors.New("the daemon serves no release of the local API this client speaks")

// Place is the clock a client keeps time by. The socket is the one the environment names (T-2).
type Place struct {
	// Now is the clock the client reads.
	Now func() time.Time
	// Sleep waits d, and returns the context's error when ctx ends first. It is how the client waits
	// between its attempts: the suite's clock moves it, so a wait of a minute takes no time.
	Sleep func(ctx context.Context, d time.Duration) error
}

// View is what a client's watch holds of the place.
type View interface {
	// Place is the place as the client read it last.
	Place() v1alpha1.Place
	// Objects are the objects the client holds, by "<kind>/<name>".
	Objects() map[string]v1alpha1.Entry
}

// Client is the code of a program that reads and drives the daemon, as far as interface 12 binds it:
// a client suite runs it with Run. A client adapts to it, as an adapter adapts to interface 2's Subject.
type Client interface {
	// Check reads discovery, and answers nil where the daemon serves a release the client speaks, an
	// error wrapping ErrUnsupported where it serves none, and another error where it cannot be
	// reached.
	Check(ctx context.Context, place Place) error
	// Watch reads the place and follows its changes until ctx ends. It returns at once, before it has
	// read anything.
	Watch(ctx context.Context, place Place) (View, error)
	// Claim claims the registration id, and answers its token.
	Claim(ctx context.Context, place Place, id string) (string, error)
	// Delete deletes the object kind/name as the controller of the binding owner.
	Delete(ctx context.Context, place Place, owner, kind, name string) error
}

// Person is the person a client signs the place in for.
type Person struct {
	// Open shows the person the address they sign in at.
	Open func(url string) error
	// Code answers the code the person pasted after signing in.
	Code func(ctx context.Context) (string, error)
}

// Login is the code of a client that signs the place in to a harness (LOGIN-4 to LOGIN-6). A client
// that offers no sign-in need not implement it: the cases that sign in skip a client that does not.
type Login interface {
	// SignIn starts a session of harness's login, hands person its url, and sends the code person
	// answers. It answers the session as it last read it, and an error unless the session succeeded.
	SignIn(ctx context.Context, place Place, harness string, person Person) (v1alpha1.LoginSession, error)
}

// Case is one test of the client suite.
type Case struct {
	// Requirement is the identifier of the requirement in ../../README.md the case tests.
	Requirement string
	// Name says what the case holds.
	Name string
	run  func(t *testing.T, c Client)
}

// Cases returns every case of the client suite.
func Cases() []Case {
	return []Case{
		{Requirement: "CLI-1", Name: "a client reaches the socket the environment names and reads discovery first", run: readsDiscoveryFirst},
		{Requirement: "CLI-1", Name: "a client reports a daemon of no release it speaks as unsupported, and one it cannot reach as unreachable", run: unsupportedIsNotUnreachable},
		{Requirement: "CLI-2", Name: "a client ignores unknown members, reads an unknown enumeration value as unknown, and skips an unknown change type", run: ignoresWhatItDoesNotKnow},
		{Requirement: "CLI-2", Name: "a client reads a Bot's auth kind, and an unknown one as unknown", run: readsTheAuthKind},
		{Requirement: "CLI-3", Name: "a client whose cursor expired reads the state again and never repeats the cursor", run: rereadsStateOnExpiry},
		{Requirement: "CLI-4", Name: "a client repeats changes at once after an answer", run: repollsAtOnce},
		{Requirement: "CLI-4", Name: "a client whose request failed waits from 1 second, doubling to at least 30", run: waitsDoubling},
		{Requirement: "CLI-4", Name: "a client waits a Retry-After at least", run: waitsRetryAfter},
		{Requirement: "CLI-5", Name: "a controller's delete names its binding as the owner", run: deleteNamesOwner},
		{Requirement: "CLI-6", Name: "a client never repeats a claim, after an answer or after none", run: neverRepeatsAClaim},
		{Requirement: "CLI-1", Name: "a client signs in only at a daemon of release 0.4 or later", run: signsInFrom040},
		{Requirement: "CLI-9", Name: "a client hands the person an https url alone", run: opensHTTPSAlone},
		{Requirement: "CLI-10", Name: "a client never repeats a code, after an answer or after none", run: neverRepeatsACode},
	}
}

// Run runs every case of the client suite against c, each as a subtest named <requirement>/<case>.
func Run(t *testing.T, c Client) {
	t.Helper()
	for _, cs := range Cases() {
		t.Run(cs.Requirement+"/"+cs.Name, func(t *testing.T) {
			cs.run(t, c)
		})
	}
}
