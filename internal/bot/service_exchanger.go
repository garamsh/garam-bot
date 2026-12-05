package bot

import (
	"context"
	"time"
)

// ServiceExchanger answers a token of one audience under the bot's own identity, and how long it
// lives. TokenSource is one.
type ServiceExchanger interface {
	Exchange(ctx context.Context, audience string) (string, time.Duration, error)
}
