package workspaceaccess

import (
	"context"
	"fmt"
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

// ToolIssuer is a place's tool proxy as the server reaches it: the tools the place holds available for a
// Bot (WS-1), the roots the proxy's certificate chains to (TRUST-1), and the Bot's tool tokens (TOK-1).
// A place with none answers a Bot that declares tools waiting_for_gateway.
type ToolIssuer interface {
	// Tools answers the tools the place holds available for the Bot of uid, as the place's own view of
	// it names them. A tool the place holds unavailable is absent. Where the place holds no view of the
	// Bot's tools yet, it answers an error that is ErrToolsNotKnown.
	Tools(ctx context.Context, bot Bot, uid string) ([]PlaceTool, error)
	// ToolTrust answers the roots the tool proxy's certificate chains to, PEM, and "" where the
	// workspace's system roots verify it.
	ToolTrust(ctx context.Context) (string, error)
	// ToolTokens answers a token for each of tools, each living an hour at most. subjects are the Bot's
	// own tokens for its federated tools, by tool name, which the proxy exchanges at each tool's issuer.
	ToolTokens(
		ctx context.Context, bot Bot, uid string, tools []PlaceTool, subjects map[string]string,
	) (map[string]access.Token, error)
}

// PlaceTool is a tool the place holds available for a Bot. Audience, where set, is the audience of the
// Bot's own token the session tokens call carries for it: the tool is federated (WS-1, TOK-1).
type PlaceTool struct {
	Name     string
	Audience string
}

// ErrToolsNotKnown is a Tools answer for a Bot whose tools the place holds no view of yet: TOK-1 waits
// for it as for an issuer, answering waiting_for_gateway, and WS-1 answers no tool.
var ErrToolsNotKnown = fmt.Errorf("%w: the place holds no view of the Bot's tools yet", errWaitingForGateway)

// RetryError is an issuer's call its gateway refused for now, naming how long to wait. It is answered
// 503 with that wait as Retry-After.
type RetryError struct {
	Err  error
	Wait time.Duration
}

func (e RetryError) Error() string { return e.Err.Error() }

func (e RetryError) Unwrap() error { return e.Err }
