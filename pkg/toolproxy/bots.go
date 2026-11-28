package toolproxy

import "context"

// Bots reads the tools the place declares for its bots (DECL-1).
type Bots interface {
	// Tool answers bot's tool name, or ErrUnknown where the place holds no bot of bot's namespace, name
	// and uid, or the bot declares no such tool. Any other error is the place unread, which refuses
	// nothing: the proxy is unavailable until it reads it.
	Tool(ctx context.Context, bot Bot, name string) (Tool, error)
}
