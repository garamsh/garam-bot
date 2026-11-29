// Package client is interface 7's client suite: the cases a bot process's workspace client must pass,
// each named for the requirement in ../../README.md it tests. A client plugs in as a Client and runs the
// suite with Run. The suite serves it a scripted connector and a clock of its own, and needs no real
// connector.
package client

import (
	"context"
	"testing"
	"time"

	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Place is what a client has at its execution place, and the clock it keeps time by.
type Place struct {
	// URL is the connector's base URL.
	URL string
	// TrustFile is a PEM file of the certificates the connector is trusted by (T-1), and
	// CredentialFile the file holding the place's credential of this interface's audience (CRED-1).
	TrustFile, CredentialFile string
	// Attachment is the Bot's attachment whose workspace the client drives.
	Attachment string
	// Now is the clock the client reads, for its proofs and its tokens' age.
	Now func() time.Time
	// Sleep waits d, and returns the context's error when ctx ends first. It is how the client waits:
	// the suite's clock moves it, so a wait of a minute takes no time.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Process is the client of one bot process.
type Process interface {
	// Phase is the phase of the workspace as the client last read it, after reading it as VER-2 says.
	// It is empty before the first answer.
	Phase() workspace.Phase
}

// Client is the code of a bot's process that drives its workspace through interface 7, as far as the
// suite holds it: it makes the process's key, acquires the workspace until it runs, writes its tokens
// and keeps writing them. A client adapts to it, as one adapts to interface 6's client suite.
type Client interface {
	// Start starts a bot's process and returns at once, before the workspace is acquired. The process
	// runs until ctx ends.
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
		{Requirement: "KEY-1", Name: "a client signs every request with one key of its own for each process, and sends none of its private key", run: keyOfItsOwn},
		{Requirement: "AUTH-2", Name: "a client answered 401 waits from 1 second, doubling to 60, reset by an answer that is not 401", run: waitsAfter401},
		{Requirement: "WS-3", Name: "a client does not read a pending workspace sooner than its Retry-After", run: waitsAPendingRetryAfter},
		{Requirement: "WS-3", Name: "a client given no Retry-After for a pending workspace waits from 1 second, doubling to 60", run: backsOffAPendingWorkspace},
		{Requirement: "VER-2", Name: "a client reads a phase it does not know as unknown, and writes no token for it", run: readsAnUnknownPhaseAsUnknown},
		{Requirement: "TOK-2", Name: "a client writes the adapter's token and the session's tokens, and writes them again before two thirds of the shortest life have passed", run: writesTokensAndRenews},
		{Requirement: "TOK-2", Name: "a client writes its tokens again at 40 minutes at most, whatever their life", run: renewsAtFortyMinutes},
		{Requirement: "TRUST-2", Name: "a client writes the model's trust with its tokens, from a read made for each write, and none where there is none", run: writesTheTrustWithTheTokens},
		{Requirement: "TRUST-2", Name: "a client writes no trust CheckTrust refuses, and no tokens with it", run: refusesATrustCheckTrustRefuses},
		{Requirement: "REN-1", Name: "a client waits a Retry-After at least, and at most 60 seconds", run: waitsRetryAfter},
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
