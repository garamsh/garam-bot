package workspaceaccess

import (
	"context"
	"time"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

// ModelIssuer obtains a Bot's model token from its place's model gateway (TOK-1), and answers the roots
// that gateway's certificate chains to (TRUST-1).
type ModelIssuer interface {
	// Available answers whether the gateway can issue now. A call without is answered
	// waiting_for_gateway, and takes nothing from the Bot's limit.
	Available(ctx context.Context) bool
	// ModelToken answers bot's model token, living an hour at most. uid is the Bot's UID.
	ModelToken(ctx context.Context, bot Bot, uid string) (access.Token, error)
	// Trust answers the roots the gateway's certificate chains to, PEM, and "" where the workspace's
	// system roots verify it.
	Trust(ctx context.Context) (string, error)
}

// ToolIssuer obtains a Bot's tool tokens from its place's tool proxy (TOK-1). A place with none answers
// a Bot that declares tools waiting_for_gateway, until the tool proxy at the place (G6) issues them.
type ToolIssuer interface {
	// ToolTokens answers a token for each of tools, each living an hour at most.
	ToolTokens(ctx context.Context, bot Bot, uid string, tools []string) (map[string]access.Token, error)
}

// RetryError is an issuer's call its gateway refused for now, naming how long to wait. It is answered
// 503 with that wait as Retry-After.
type RetryError struct {
	Err  error
	Wait time.Duration
}

func (e RetryError) Error() string { return e.Err.Error() }

func (e RetryError) Unwrap() error { return e.Err }
