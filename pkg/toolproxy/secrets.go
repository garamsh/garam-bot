package toolproxy

import "context"

// Secrets reads a secretRef tool's credential at the place, for each call (CALL-3).
type Secrets interface {
	// Credential answers the bearer token of bot's tool, or ErrNoCredential where the place holds none
	// now.
	Credential(ctx context.Context, bot Bot, tool string) (string, error)
}
