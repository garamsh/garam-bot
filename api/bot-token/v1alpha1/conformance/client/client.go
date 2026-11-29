// Package client is interface 6's client suite: the cases a bot token client must pass, each named for
// the requirement in ../../README.md it tests. A client plugs in as a Client and runs the suite with
// Run. The suite serves it a scripted connector and a clock of its own, and needs no real connector.
package client

import (
	"context"
	"testing"
	"time"
)

// Place is what a client has at its execution place, and the clock it keeps time by.
type Place struct {
	// URL is the connector's base URL.
	URL string
	// TrustFile is a PEM file of the certificates the connector is trusted by (T-1), and
	// CredentialFile the file the place writes its credential to (CRED-1).
	TrustFile, CredentialFile string
	// Now is the clock the client reads for its token's age.
	Now func() time.Time
	// Sleep waits d, and returns the context's error when ctx ends first. It is how the client waits
	// between its attempts: the suite's clock moves it, so a wait of a minute takes no time.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Process is the client of one bot process.
type Process interface {
	// Token is the token the client holds and may use now, and empty where it holds none, because it
	// has none yet, its expires_in has passed, or garam refused it.
	Token() string
	// Refused tells the client that garam refused token with 401.
	Refused(token string)
}

// Client is the code of a bot's process that obtains its garam token, as far as interface 6 binds it:
// a client suite runs it with Run. A client adapts to it, as an adapter adapts to interface 2's Subject.
type Client interface {
	// Start starts a bot's process: it makes its key, obtains a token from the connector and keeps
	// obtaining it until ctx ends. It returns at once, before the first token.
	Start(ctx context.Context, place Place) (Process, error)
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
		{Requirement: "KEY-1", Name: "a client makes a key of its own for each process, and sends none of its private key", run: keyOfItsOwn},
		{Requirement: "REN-1", Name: "a client obtains a new token before two thirds of the current one's life have passed", run: renewsBeforeTwoThirds},
		{Requirement: "REN-1", Name: "a client keeps using the token while the renewal fails, and holds none once its life has passed", run: keepsTheTokenToItsExpiry},
		{Requirement: "REN-1", Name: "a client obtains a new token at once where garam refuses the one it holds", run: renewsAtOnceWhenRefused},
		{Requirement: "REN-2", Name: "a client whose request failed waits from 1 second, doubling to 60, reset by a 200", run: waitsDoublingTo60},
		{Requirement: "REN-3", Name: "a client waits a Retry-After at least, and at most 60 seconds", run: waitsRetryAfter},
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
