package toolproxy

import (
	"context"

	"github.com/go-jose/go-jose/v4"
)

// Place reads the tools the place declares for its bots (DECL-1), each with its credential, from one
// reading of the place, so a tool and the credential sent with it are never of two readings.
type Place interface {
	// Tool answers bot's tool name and, for a secretRef tool, the credential the place holds for it
	// now, read for each call (CALL-3): "" where it holds none, and for any other mode. It answers
	// ErrUnknown where the place holds no bot of bot's namespace, name and uid, or the bot declares no
	// such tool. Any other error is the place unread, which refuses nothing: the proxy is unavailable
	// until it reads it. No error it answers carries a credential.
	Tool(ctx context.Context, bot Bot, name string) (Tool, string, error)
}

// Keys reads the keys the place's issuer credentials are signed with (ISS-1): at a cluster, the API
// server's ServiceAccount token keys.
type Keys interface {
	Keys(ctx context.Context) (jose.JSONWebKeySet, error)
}

// Pods reads whether the Pod a credential is bound to is live: at a cluster, a Pod of the issuer's
// namespace, of that name and UID, that has not ended and is not being deleted. Interface 8 does not
// require the binding (ISS-1); this implementation does at a cluster, and a place whose credentials
// name no Pod switches the check off with Config.PodBindingOff.
type Pods interface {
	PodLive(ctx context.Context, namespace, name, uid string) (bool, error)
}
