package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	v1alpha1 "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// The token files a client writes (interface 2's MODEL-1, MODEL-2 and TOOL-1).
const (
	modelToken = v1alpha1.TokenDir + "model/token"
	modelTrust = v1alpha1.TokenDir + "model/trust.pem"
	toolToken  = v1alpha1.TokenDir + "tools/search/token"
)

// scene is a client started against a scripted connector and a clock the suite moves.
type scene struct {
	t    *testing.T
	clk  *clock
	conn *connector
	proc Process
}

// start starts c's process against a connector that setup has scripted.
func start(t *testing.T, c Client, setup func(*connector)) *scene {
	t.Helper()
	clk := newClock()
	conn := newConnector(t, clk)
	if setup != nil {
		setup(conn)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	proc, err := c.Start(ctx, conn.place(t))
	if err != nil {
		t.Fatalf("the client did not start: %v", err)
	}
	return &scene{t: t, clk: clk, conn: conn, proc: proc}
}

// nextWait waits for the client's n-th wait, and answers it. The client makes no request while it waits.
func (s *scene) nextWait(n int) time.Duration {
	s.t.Helper()
	d := s.clk.waited(s.t, n)[n-1]
	before := s.conn.count()
	time.Sleep(20 * time.Millisecond)
	if after := s.conn.count(); after != before {
		s.t.Fatalf("the client made %d requests while it waited %s", after-before, d)
	}
	return d
}

// tokenWrite waits for the n-th write that carries the model's token, and answers it.
func (s *scene) tokenWrite(n int) write {
	s.t.Helper()
	var found write
	await(s.t, func() bool {
		seen := 0
		for _, w := range s.conn.written() {
			if _, ok := w.content(modelToken); ok {
				if seen++; seen == n {
					found = w
					return true
				}
			}
		}
		return false
	}, "the client wrote the model's token %d times", n)
	return found
}

func keyOfItsOwn(t *testing.T, c Client) {
	var thumbprints []string
	for range 2 {
		s := start(t, c, nil)
		s.tokenWrite(1)
		requests := s.conn.seen()
		if len(requests) < 4 {
			t.Fatalf("the client made %d requests to acquire and write, fewer than the four it takes", len(requests))
		}
		for _, r := range requests {
			var protected struct {
				JWK map[string]any `json:"jwk"`
			}
			if err := json.Unmarshal([]byte(r.header), &protected); err != nil || protected.JWK["kty"] != "EC" {
				t.Fatalf("a proof carries no public key: %s", r.header)
			}
			if _, private := protected.JWK["d"]; private {
				t.Fatal("KEY-1: a proof carries the private key")
			}
			if r.thumbprint != requests[0].thumbprint {
				t.Fatal("KEY-1: the process signed its requests with more than one key")
			}
		}
		thumbprints = append(thumbprints, requests[0].thumbprint)
	}
	if thumbprints[0] == thumbprints[1] {
		t.Fatal("KEY-1: two processes share one key")
	}
}

func waitsAfter401(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) {
		c.then(unauthorized, unauthorized, unauthorized, unauthorized, unauthorized, unauthorized, unauthorized, unauthorized)
	})
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		got := s.nextWait(i + 1)
		if got != want*time.Second {
			t.Fatalf("AUTH-2: wait %d after a 401 is %s, not %s", i+1, got, want*time.Second)
		}
		if requests := s.conn.count(); requests != i+1 {
			t.Fatalf("AUTH-2: the client made %d requests before its wait %d, not %d", requests, i+1, i+1)
		}
		s.clk.Advance(got)
	}
	s.tokenWrite(1)
	renewal := s.nextWait(9)
	// An answer that is not 401 has reset the wait.
	s.conn.then(unauthorized)
	s.clk.Advance(renewal)
	if got := s.nextWait(10); got != time.Second {
		t.Fatalf("AUTH-2: the first wait after answers that are not 401 is %s, not 1s", got)
	}
}

func waitsAPendingRetryAfter(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) {
		c.says(answer{Phase: workspace.PhasePending, RetryAfter: 30}, answer{Phase: workspace.PhaseRunning})
	})
	wait := s.nextWait(1)
	if wait < 30*time.Second {
		t.Fatalf("WS-3: the client waits %s to read a workspace that answered a Retry-After of 30s", wait)
	}
	if requests := s.conn.count(); requests != 1 {
		t.Fatalf("WS-3: the client made %d requests before the Retry-After passed, not 1", requests)
	}
	s.clk.Advance(wait)
	s.tokenWrite(1)
}

func backsOffAPendingWorkspace(t *testing.T, c Client) {
	pending := answer{Phase: workspace.PhasePending}
	s := start(t, c, func(c *connector) {
		c.says(pending, pending, pending, pending, pending, pending, pending, pending, answer{Phase: workspace.PhaseRunning})
	})
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		got := s.nextWait(i + 1)
		if got != want*time.Second {
			t.Fatalf("WS-3: wait %d for a pending workspace with no Retry-After is %s, not %s", i+1, got, want*time.Second)
		}
		s.clk.Advance(got)
	}
	s.tokenWrite(1)
}

func readsAnUnknownPhaseAsUnknown(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) {
		c.says(answer{Phase: "Hibernating"}, answer{Phase: workspace.PhaseRunning})
	})
	wait := s.nextWait(1)
	if got := s.proc.Phase(); got != workspace.PhaseUnknown {
		t.Fatalf("VER-2: the client reads the phase \"Hibernating\" as %q, not %q", got, workspace.PhaseUnknown)
	}
	if writes := s.conn.written(); len(writes) != 0 {
		t.Fatalf("VER-2: the client wrote %d files for a workspace of a phase it does not know", len(writes))
	}
	s.clk.Advance(wait)
	s.tokenWrite(1)
	if got := s.proc.Phase(); got != workspace.PhaseRunning {
		t.Fatalf("a running workspace is read as %q", got)
	}
}

func writesTokensAndRenews(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) { c.lives(3600, 600) })
	first := s.tokenWrite(1)
	if len(first.files) < 3 || first.files[0].Path != agent.TokenPath {
		t.Fatalf("TOK-2: the write is not the adapter's token first, then the session's: %v", paths(first))
	}
	adapter, _ := first.content(agent.TokenPath)
	if len(adapter) < 22 {
		t.Fatalf("TOK-2: the adapter's token is %d characters, fewer than 128 bits take", len(adapter))
	}
	if got, _ := first.content(modelToken); got != "model-token-1" {
		t.Fatalf("TOK-2: the model's token file holds %q", got)
	}
	if got, _ := first.content(toolToken); got != "search-token-1" {
		t.Fatalf("TOK-2: the tool's token file holds %q", got)
	}
	wait := s.nextWait(1)
	if wait <= 0 || wait > 400*time.Second {
		t.Fatalf("TOK-2: the client writes again after %s, not within two thirds of the shortest life, 400s", wait)
	}
	s.clk.Advance(wait)
	second := s.tokenWrite(2)
	if got, _ := second.content(modelToken); got != "model-token-2" {
		t.Fatalf("TOK-2: the second write holds the model's token %q, not the one obtained for it", got)
	}
	if again, _ := second.content(agent.TokenPath); again == adapter {
		t.Fatal("TOK-2: the adapter's token is written again unchanged")
	}
}

func renewsAtFortyMinutes(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) { c.lives(7200, 7200) })
	s.tokenWrite(1)
	wait := s.nextWait(1)
	if wait <= 0 || wait > 40*time.Minute {
		t.Fatalf("TOK-2: the client writes tokens of two hours again after %s, not within 40 minutes", wait)
	}
}

func writesTheTrustWithTheTokens(t *testing.T, c Client) {
	var first, second string
	s := start(t, c, func(c *connector) {
		first = string(c.certificate())
		second = anotherCertificate(t)
		c.trusts(first)
	})
	one := s.tokenWrite(1)
	if got, ok := one.content(modelTrust); !ok || got != first {
		t.Fatalf("TRUST-2: the write of the tokens holds the trust %q, not the model's", got)
	}
	wait := s.nextWait(1)
	s.conn.trusts(second)
	s.clk.Advance(wait)
	two := s.tokenWrite(2)
	if got, _ := two.content(modelTrust); got != second {
		t.Fatalf("TRUST-2: the write holds the trust %q, not the one the workspace answered since", got)
	}
	if two.reads <= one.reads {
		t.Fatal("TRUST-2: the client wrote the trust without a read of the workspace made for the write")
	}

	// Control: a workspace that answers no trust has none written.
	bare := start(t, c, nil)
	if _, ok := bare.tokenWrite(1).content(modelTrust); ok {
		t.Fatal("TRUST-2: the client wrote a trust the workspace did not answer")
	}
}

func refusesATrustCheckTrustRefuses(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) { c.trusts("not a certificate") })
	wait := s.nextWait(1)
	for _, w := range s.conn.written() {
		if _, ok := w.content(modelToken); ok {
			t.Fatal("TRUST-2: the client wrote tokens with a trust CheckTrust refuses")
		}
		if _, ok := w.content(modelTrust); ok {
			t.Fatal("TRUST-2: the client wrote a trust CheckTrust refuses")
		}
	}
	good := string(s.conn.certificate())
	s.conn.trusts(good)
	s.clk.Advance(wait)
	if got, _ := s.tokenWrite(1).content(modelTrust); got != good {
		t.Fatalf("TRUST-2: the client wrote the trust %q once the workspace answered a good one", got)
	}
}

func waitsRetryAfter(t *testing.T, c Client) {
	s := start(t, c, func(c *connector) { c.then(unavailableTokens(5), unavailableTokens(300)) })
	first := s.nextWait(1)
	if first < 5*time.Second || first > time.Minute {
		t.Fatalf("REN-1: the client waits %s after a Retry-After of 5s, at least 5s and at most 60s", first)
	}
	s.clk.Advance(first)
	if second := s.nextWait(2); second != time.Minute {
		t.Fatalf("REN-1: the client waits %s after a Retry-After of 300s, not 60s", second)
	}
}

func paths(w write) []string {
	var out []string
	for _, f := range w.files {
		out = append(out, f.Path)
	}
	return out
}

// anotherCertificate is a PEM certificate under a key of its own, unlike every httptest server's, which
// share one.
func anotherCertificate(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
