package toolproxy

import (
	"syscall"
	"time"
)

// SetHeaderTimeout shortens how long a server may take to begin its answer, until restore is called.
func SetHeaderTimeout(d time.Duration) (restore func()) {
	old := headerTimeout
	headerTimeout = d
	return func() { headerTimeout = old }
}

// Control is the check p's dialer makes of each address it connects to.
func Control(p *Proxy) func(network, address string, c syscall.RawConn) error { return p.control }

// HeldUntil is when the exchanged token p holds for uid's tool expires, zero where none is held.
func HeldUntil(p *Proxy, uid, tool string) time.Time {
	p.held.mu.Lock()
	defer p.held.mu.Unlock()
	return p.held.tokens[heldKey{uid, tool}].expires
}
