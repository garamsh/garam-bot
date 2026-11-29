// Package reader is interface 1's reader suite: the cases a program that reads the declaration's kinds
// and acts on them must pass, each named for the requirement in ../../README.md it tests. A reader
// plugs in through one interface for each group of obligations it meets, and runs the suite with Run;
// a group it does not meet stays unplugged, and its cases are skipped, named and not passing.
//
// The suite hands a reader the world it reads as a World, a plain value, and holds what the reader
// answers. A reader's binding builds its own cluster, or its own fakes, from the World.
package reader

import (
	"context"
	"testing"

	v1alpha1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
)

// Namespace is the namespace the suite puts the objects it names in.
const Namespace = "conformance"

// Secret is a Secret of the world.
type Secret struct {
	Namespace, Name string
	Annotations     map[string]string
	// Data is the Secret's keys and their values.
	Data map[string]string
}

// World is what a reader reads.
type World struct {
	// Secrets are the Secrets of every namespace.
	Secrets []Secret
	// Bots are the Bots of every namespace, each with its namespace, name, generation and creation time.
	Bots []v1alpha1.Bot
	// APIAudiences are the audiences the place's Kubernetes API server accepts.
	APIAudiences []string
	// Issue is the place's issuer for a federated tool: it issues the bot's subject token for audience,
	// exchanges it at the tool's issuer asking for scope, and answers the token the tool's server takes.
	// A reader that never issues a subject for an audience never calls it with that audience.
	Issue func(audience, scope string) (token string, err error)
}

// SecretResolver is a reader that resolves a Bot's secret references (SEC-2).
type SecretResolver interface {
	// Resolve returns the value of ref as the reader resolves it for bot, and false where it resolves
	// to nothing.
	Resolve(ctx context.Context, w World, bot v1alpha1.Bot, ref v1alpha1.SecretKeyRef) (value []byte, ok bool)
}

// ToolCredentials is a reader that adds a Bot's tools' credentials to its calls (TOOL-2).
type ToolCredentials interface {
	// Credential returns the bearer token the reader adds to a call by bot's tool to url, and false
	// where it adds none: where the tool is held unavailable, or url is not one it is added to.
	Credential(ctx context.Context, w World, bot v1alpha1.Bot, tool, url string) (token string, ok bool)
}

// Attacher is a reader that attaches the workspaces of the Bots it reads (WS-1, VER-2).
type Attacher interface {
	// Attached returns, for each Bot of the world by name, the names of the attachments the reader
	// attached. A Bot attached nothing is absent or empty.
	Attached(ctx context.Context, w World) map[string][]string
}

// StatusWriter is what runs a Bot and writes its status (STA-1).
type StatusWriter interface {
	// Status returns the status the runner writes for bot, the spec of its current generation run, while
	// its process runs or does not.
	Status(ctx context.Context, bot v1alpha1.Bot, running bool) v1alpha1.BotStatus
}

// Readers are the interfaces a reader plugs in. A nil one is a group the reader does not meet.
type Readers struct {
	Secrets    SecretResolver
	Tools      ToolCredentials
	Workspaces Attacher
	Status     StatusWriter
}

// group is a group of cases, and the interface a reader plugs in for it.
type group string

const (
	groupSecrets    group = "SecretResolver"
	groupTools      group = "ToolCredentials"
	groupWorkspaces group = "Attacher"
	groupStatus     group = "StatusWriter"
)

func (g group) plugged(r Readers) bool {
	switch g {
	case groupSecrets:
		return r.Secrets != nil
	case groupTools:
		return r.Tools != nil
	case groupWorkspaces:
		return r.Workspaces != nil
	case groupStatus:
		return r.Status != nil
	}
	return false
}

// Case is one test of the reader suite.
type Case struct {
	// Requirement is the identifier of the requirement in ../../README.md the case tests.
	Requirement string
	// Name says what the case holds.
	Name  string
	group group
	run   func(t *testing.T, r Readers)
}

// Run runs every case against the readers plugged in, each as a subtest named <requirement>/<case>. A
// case whose interface is not plugged is skipped.
func Run(t *testing.T, r Readers) {
	t.Helper()
	for _, c := range Cases() {
		t.Run(c.Requirement+"/"+c.Name, func(t *testing.T) {
			if !c.group.plugged(r) {
				t.Skip("not plugged: " + string(c.group))
			}
			c.run(t, r)
		})
	}
}
