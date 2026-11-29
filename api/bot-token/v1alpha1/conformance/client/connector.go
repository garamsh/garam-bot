package client

import (
	"crypto"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	v1alpha1 "github.com/garamsh/garam-bot/api/bot-token/v1alpha1"
)

// step is one scripted answer of the connector to a request that has passed its proof and nonce: a
// refusal of Status, with Code and, where it is more than 0, a Retry-After.
type step struct {
	Status     int
	Code       v1alpha1.Code
	RetryAfter int
}

var (
	unavailable  = step{Status: http.StatusServiceUnavailable, Code: v1alpha1.CodeTemporarilyUnavailable}
	unauthorized = step{Status: http.StatusUnauthorized, Code: v1alpha1.CodeInvalidCredential}
)

// attempt is one request that reached the connector's answer.
type attempt struct {
	at         time.Time
	credential string
	// header is the raw protected header of the proof.
	header string
}

// connector is the scripted connector the suite serves a client: it asks for a nonce, verifies the
// proof, then answers each request the script names, and a token once the script is spent.
type connector struct {
	clk    *clock
	server *httptest.Server

	mu        sync.Mutex
	script    []step
	expiresIn int64
	attempts  []attempt
	bound     map[string]string
	tokens    []string
}

func newConnector(t *testing.T, clk *clock) *connector {
	t.Helper()
	c := &connector{clk: clk, expiresIn: 3600, bound: map[string]string{}}
	c.server = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	c.server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	c.server.StartTLS()
	t.Cleanup(c.server.Close)
	return c
}

// place writes the files of a client's place for c.
func (c *connector) place(t *testing.T) Place {
	t.Helper()
	dir := t.TempDir()
	trust, credential := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.server.Certificate().Raw})
	if err := os.WriteFile(trust, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credential, []byte("credential-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Place{URL: c.server.URL, TrustFile: trust, CredentialFile: credential, Now: c.clk.Now, Sleep: c.clk.Sleep}
}

func (c *connector) htu() string { return c.server.URL + v1alpha1.TokenPath }

func (c *connector) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != v1alpha1.TokenPath {
		reply(w, http.StatusNotFound, v1alpha1.ErrorBody{Error: "not_found"})
		return
	}
	credential, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || credential == "" {
		reply(w, http.StatusUnauthorized, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidCredential})
		return
	}
	askNonce := func() {
		w.Header().Set(v1alpha1.HeaderNonce, "nonce-1")
		reply(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeUseDPoPNonce, HTU: c.htu()})
	}
	proof := r.Header.Get(v1alpha1.HeaderProof)
	if proof == "" {
		askNonce()
		return
	}
	key, header, claims, ok := verifyProof(proof)
	if !ok || claims["htm"] != http.MethodPost || claims["htu"] != c.htu() || claims["jti"] == "" {
		reply(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidDPoPProof})
		return
	}
	if claims["nonce"] != "nonce-1" {
		askNonce()
		return
	}
	c.attempts = append(c.attempts, attempt{at: c.clk.Now(), credential: credential, header: header})
	if len(c.script) > 0 {
		next := c.script[0]
		c.script = c.script[1:]
		if next.RetryAfter > 0 {
			w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(next.RetryAfter))
		}
		reply(w, next.Status, v1alpha1.ErrorBody{Error: next.Code})
		return
	}
	token := "garam_bt_" + rand.Text()
	sum, _ := key.Thumbprint(crypto.SHA256)
	c.bound[token] = base64.RawURLEncoding.EncodeToString(sum)
	c.tokens = append(c.tokens, token)
	reply(w, http.StatusOK, v1alpha1.Token{AccessToken: token, TokenType: v1alpha1.TokenTypeDPoP, ExpiresIn: c.expiresIn})
}

// then queues the answers the connector gives the next requests, one each.
func (c *connector) then(steps ...step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.script = append(c.script, steps...)
}

// lives sets the expires_in of every token answered from now on.
func (c *connector) lives(seconds int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expiresIn = seconds
}

func (c *connector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.attempts)
}

func (c *connector) answered() []attempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]attempt(nil), c.attempts...)
}

// boundTo answers the thumbprint of the key token is bound to, empty for a token never answered.
func (c *connector) boundTo(token string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bound[token]
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// verifyProof verifies proof by the key its header carries, as garam does, and answers that key, the raw
// protected header and the claims.
func verifyProof(proof string) (*jose.JSONWebKey, string, map[string]any, bool) {
	signed, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return nil, "", nil, false
	}
	signature := signed.Signatures[0]
	if signature.Header.JSONWebKey == nil || signature.Header.ExtraHeaders[jose.HeaderType] != "dpop+jwt" {
		return nil, "", nil, false
	}
	payload, err := signed.Verify(signature.Header.JSONWebKey)
	if err != nil {
		return nil, "", nil, false
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil, "", nil, false
	}
	header, err := base64.RawURLEncoding.DecodeString(strings.SplitN(proof, ".", 2)[0])
	if err != nil {
		return nil, "", nil, false
	}
	return signature.Header.JSONWebKey, string(header), claims, true
}
