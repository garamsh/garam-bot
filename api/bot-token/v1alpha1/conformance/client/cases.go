package client

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// scene is a client started against a scripted connector and a clock the suite moves.
type scene struct {
	t    *testing.T
	clk  *clock
	conn *connector
	proc Process
}

// start starts c's process against a connector whose tokens live life seconds, and answers the
// script's steps before the first token.
func start(t *testing.T, c Client, life int64, script ...step) *scene {
	t.Helper()
	clk := newClock()
	conn := newConnector(t, clk)
	conn.lives(life)
	conn.then(script...)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	proc, err := c.Start(ctx, conn.place(t))
	if err != nil {
		t.Fatalf("the client did not start: %v", err)
	}
	return &scene{t: t, clk: clk, conn: conn, proc: proc}
}

// token waits for the client to hold a token, and answers it.
func (s *scene) token() string {
	s.t.Helper()
	await(s.t, func() bool { return s.proc.Token() != "" }, "the client holds no token")
	return s.proc.Token()
}

// nextWait waits for the client's n-th wait, and answers it. The client has made n attempts by then.
func (s *scene) nextWait(n int) time.Duration {
	s.t.Helper()
	d := s.clk.waited(s.t, n)[n-1]
	if got := s.conn.count(); got != n {
		s.t.Fatalf("the client made %d attempts before its wait %d, not %d: it does not wait between attempts", got, n, n)
	}
	return d
}

func keyOfItsOwn(t *testing.T, c Client) {
	first, second := start(t, c, 3600), start(t, c, 3600)
	a, b := first.token(), second.token()
	if first.conn.boundTo(a) == "" || second.conn.boundTo(b) == "" {
		t.Fatal("the token is not bound to the proof's key")
	}
	// The two connectors are not the same, so the keys are compared by what each saw of its process.
	for _, s := range []*scene{first, second} {
		for _, at := range s.conn.answered() {
			var protected struct {
				JWK map[string]any `json:"jwk"`
			}
			if err := json.Unmarshal([]byte(at.header), &protected); err != nil || protected.JWK["kty"] != "EC" {
				t.Fatalf("the proof carries no public key: %s", at.header)
			}
			if _, private := protected.JWK["d"]; private {
				t.Fatal("KEY-1: the proof carries the private key")
			}
		}
	}
	if first.conn.boundTo(a) == second.conn.boundTo(b) {
		t.Fatal("KEY-1: two processes share one key")
	}
}

func renewsBeforeTwoThirds(t *testing.T, c Client) {
	s := start(t, c, 3600)
	held := s.token()
	wait := s.nextWait(1)
	if wait <= 0 || wait > 2400*time.Second {
		t.Fatalf("REN-1: the client waits %s to renew a token of an hour, not up to 40 minutes", wait)
	}
	s.clk.Advance(wait)
	await(t, func() bool { return s.proc.Token() != "" && s.proc.Token() != held }, "the client did not renew after %s", wait)
	if s.conn.boundTo(held) != s.conn.boundTo(s.proc.Token()) {
		t.Fatal("KEY-1: the process changed its key between tokens")
	}
}

func keepsTheTokenToItsExpiry(t *testing.T, c Client) {
	s := start(t, c, 60)
	held := s.token()
	s.conn.then(unavailable, unavailable, unavailable, unavailable, unavailable, unavailable, unavailable, unavailable)
	s.clk.Advance(s.nextWait(1))
	s.nextWait(2)
	if got := s.proc.Token(); got != held {
		t.Fatalf("REN-1: the client holds %q while the renewal fails, not the token it holds", got)
	}
	s.clk.Advance(60 * time.Second)
	await(t, func() bool { return s.proc.Token() == "" }, "REN-1: the client still holds a token past its expires_in")
}

func renewsAtOnceWhenRefused(t *testing.T, c Client) {
	s := start(t, c, 3600)
	held := s.token()
	s.proc.Refused("garam_bt_another")
	if s.proc.Token() != held {
		t.Fatal("REN-1: a token the client does not hold dropped the one it holds")
	}
	s.proc.Refused(held)
	if s.proc.Token() == held {
		t.Fatal("REN-1: the client answers the token garam refused")
	}
	// No clock moves: the new token is not waited for.
	await(t, func() bool { return s.proc.Token() != "" && s.proc.Token() != held }, "REN-1: the client did not obtain a token at once")
}

func waitsDoublingTo60(t *testing.T, c Client) {
	// Eight failures, alternating the two the rule names (503 and 401 invalid_credential), then a 200, then a failure.
	s := start(t, c, 3600, unavailable, unauthorized, unavailable, unauthorized, unavailable, unauthorized, unavailable, unauthorized)
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
	for i, w := range want {
		got := s.nextWait(i + 1)
		if got != w*time.Second {
			t.Fatalf("REN-2: wait %d is %s, not %s", i+1, got, w*time.Second)
		}
		s.clk.Advance(got)
	}
	renewal := s.nextWait(len(want) + 1)
	if s.token() == "" || renewal <= time.Minute {
		t.Fatalf("REN-2: after a 200 the client waits %s to renew, not the token's life", renewal)
	}
	s.conn.then(unavailable)
	s.clk.Advance(renewal)
	if got := s.nextWait(len(want) + 2); got != time.Second {
		t.Fatalf("REN-2: the first wait after a 200 is %s, not 1s", got)
	}
}

func waitsRetryAfter(t *testing.T, c Client) {
	s := start(t, c, 3600,
		step{Status: 429, Code: "temporarily_unavailable", RetryAfter: 5},
		step{Status: 503, Code: "temporarily_unavailable", RetryAfter: 300},
	)
	first := s.nextWait(1)
	if first < 5*time.Second || first > time.Minute {
		t.Fatalf("REN-3: the client waits %s after a Retry-After of 5s, at least 5s and at most 60s", first)
	}
	s.clk.Advance(first)
	if second := s.nextWait(2); second != time.Minute {
		t.Fatalf("REN-3: the client waits %s after a Retry-After of 300s, not 60s", second)
	}
}
