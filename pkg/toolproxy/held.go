package toolproxy

import (
	"sync"
	"time"
)

// maxHeld bounds the exchanged tokens held at once before the expired ones are dropped.
const maxHeld = 4096

// heldKey is a federated tool of a bot.
type heldKey struct {
	uid, tool string
}

type heldToken struct {
	token   string
	expires time.Time
}

// held is each federated tool's exchanged token, for the life of the tool token issued with it (FED-2).
// It is the proxy's memory alone, so a restart loses it.
type held struct {
	mu     sync.Mutex
	tokens map[heldKey]heldToken
}

// hold holds token for uid's tool until expires, replacing any held before.
func (h *held) hold(uid, tool, token string, expires, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tokens == nil {
		h.tokens = map[heldKey]heldToken{}
	}
	if len(h.tokens) >= maxHeld {
		for key, t := range h.tokens {
			if !now.Before(t.expires) {
				delete(h.tokens, key)
			}
		}
	}
	h.tokens[heldKey{uid, tool}] = heldToken{token: token, expires: expires}
}

// token answers the token held for uid's tool, where one is held and has not expired.
func (h *held) token(uid, tool string, now time.Time) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tokens[heldKey{uid, tool}]
	if !ok || !now.Before(t.expires) {
		return "", false
	}
	return t.token, true
}

// size is how many tokens are held, expired ones not yet dropped among them.
func (h *held) size() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.tokens)
}
