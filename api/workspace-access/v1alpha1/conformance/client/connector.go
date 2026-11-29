package client

import (
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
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

	v1alpha1 "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

const (
	attachment = "main"
	credential = "credential-1"
	// maxBody bounds what the connector reads of a request.
	maxBody = 1 << 20
)

// step is one scripted answer of the connector, given to the next request whose path ends with On
// (any request where On is empty) in place of its own answer.
type step struct {
	On         string
	Status     int
	Code       v1alpha1.Code
	RetryAfter int
}

var (
	unauthorized = step{Status: http.StatusUnauthorized, Code: v1alpha1.CodeInvalidCredential}
	// unavailableTokens is a 503 of the session tokens call.
	unavailableTokens = func(retryAfter int) step {
		return step{On: v1alpha1.TokensSuffix, Status: http.StatusServiceUnavailable, Code: v1alpha1.CodeTemporarilyUnavailable, RetryAfter: retryAfter}
	}
)

// answer is what the connector says of the workspace, in the order it says it: each acquire and read
// takes the next, and the last stands.
type answer struct {
	Phase      workspace.Phase
	RetryAfter int
}

// request is one request that reached the connector, and what the client signed it with.
type request struct {
	method, suffix string
	at             time.Time
	thumbprint     string
	header         string
}

// write is one write of files the connector took.
type write struct {
	at    time.Time
	files []v1alpha1.File
	// reads is how many reads of the workspace had been answered when it was made.
	reads int
}

func (w write) content(path string) (string, bool) {
	for _, f := range w.files {
		if f.Path == path {
			return string(f.Content), true
		}
	}
	return "", false
}

// connector is the scripted connector the suite serves a client: it verifies each request's proof, then
// answers the script, then the workspace, the session tokens and the writes of files.
type connector struct {
	clk    *clock
	server *httptest.Server

	mu       sync.Mutex
	script   []step
	answers  []answer
	trust    string
	modelTTL int64
	toolTTL  int64
	requests []request
	writes   []write
	reads    int
	issued   int
	jtis     map[string]bool
}

func newConnector(t *testing.T, clk *clock) *connector {
	t.Helper()
	c := &connector{clk: clk, modelTTL: 3600, toolTTL: 3600, jtis: map[string]bool{}}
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
	trust, credentialFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	if err := os.WriteFile(trust, c.certificate(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialFile, []byte(credential+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Place{
		URL: c.server.URL, TrustFile: trust, CredentialFile: credentialFile, Attachment: attachment,
		Now: c.clk.Now, Sleep: c.clk.Sleep,
	}
}

// certificate is the connector's own certificate as PEM, which doubles as a root a model's trust can name.
func (c *connector) certificate() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.server.Certificate().Raw})
}

func (c *connector) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	suffix := strings.TrimPrefix(r.URL.Path, v1alpha1.WorkspacesPath+attachment)
	if !strings.HasPrefix(r.URL.Path, v1alpha1.WorkspacesPath+attachment) {
		reply(w, http.StatusNotFound, v1alpha1.ErrorBody{Error: v1alpha1.CodeNotFound})
		return
	}
	key, header, ok := c.verify(r)
	if !ok {
		w.Header().Set(v1alpha1.HeaderAuthenticate, `DPoP error="invalid_dpop_proof", algs="ES256"`)
		reply(w, http.StatusUnauthorized, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidDPoPProof})
		return
	}
	sum, _ := key.Thumbprint(crypto.SHA256)
	c.requests = append(c.requests, request{
		method: r.Method, suffix: suffix, at: c.clk.Now(), header: header,
		thumbprint: base64.RawURLEncoding.EncodeToString(sum),
	})
	for i, s := range c.script {
		if s.On != "" && !strings.HasSuffix(suffix, s.On) {
			continue
		}
		c.script = append(c.script[:i:i], c.script[i+1:]...)
		if s.Status == http.StatusUnauthorized {
			w.Header().Set(v1alpha1.HeaderAuthenticate, `DPoP error="`+string(s.Code)+`", algs="ES256"`)
		}
		if s.RetryAfter > 0 {
			w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(s.RetryAfter))
		}
		reply(w, s.Status, v1alpha1.ErrorBody{Error: s.Code})
		return
	}
	switch {
	case suffix == "" && (r.Method == http.MethodPut || r.Method == http.MethodGet):
		c.workspace(w, r.Method == http.MethodGet)
	case suffix == v1alpha1.TokensSuffix && r.Method == http.MethodPost:
		c.tokens(w)
	case suffix == v1alpha1.FilesSuffix && r.Method == http.MethodPut:
		c.files(w, r)
	default:
		reply(w, http.StatusNotFound, v1alpha1.ErrorBody{Error: v1alpha1.CodeNotFound})
	}
}

// workspace answers an acquire or a read with the next scripted answer, and running once they are spent.
func (c *connector) workspace(w http.ResponseWriter, read bool) {
	next := answer{Phase: workspace.PhaseRunning}
	switch {
	case len(c.answers) > 1:
		next, c.answers = c.answers[0], c.answers[1:]
	case len(c.answers) == 1:
		next = c.answers[0]
		c.answers = nil
	}
	if read {
		c.reads++
	}
	if next.RetryAfter > 0 {
		w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(next.RetryAfter))
	}
	reply(w, http.StatusOK, v1alpha1.Workspace{
		Attachment: attachment, Phase: next.Phase,
		Model: v1alpha1.Model{BaseURL: "https://gateway.test/", Trust: c.trust},
		Tools: []v1alpha1.Tool{{Name: "search", URL: "https://tools.test/search"}},
	})
}

func (c *connector) tokens(w http.ResponseWriter) {
	c.issued++
	n := strconv.Itoa(c.issued)
	reply(w, http.StatusOK, v1alpha1.SessionTokens{
		Model: v1alpha1.Token{Token: "model-token-" + n, ExpiresIn: c.modelTTL},
		Tools: map[string]v1alpha1.Token{"search": {Token: "search-token-" + n, ExpiresIn: c.toolTTL}},
	})
}

func (c *connector) files(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	var files v1alpha1.Files
	if err != nil || json.Unmarshal(body, &files) != nil || len(files.Files) == 0 || len(files.Files) > v1alpha1.MaxFiles {
		reply(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalid})
		return
	}
	for _, f := range files.Files {
		if err := v1alpha1.CheckTokenPath(f.Path); err != nil {
			reply(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalid, Path: f.Path})
			return
		}
	}
	c.writes = append(c.writes, write{at: c.clk.Now(), files: files.Files, reads: c.reads})
	w.WriteHeader(http.StatusNoContent)
}

// verify verifies the request's proof as PROOF-1 asks: its key, its method, its URL, the credential's
// hash and a jti not seen. It answers the key and the raw protected header.
func (c *connector) verify(r *http.Request) (*jose.JSONWebKey, string, bool) {
	presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || presented != credential {
		return nil, "", false
	}
	proof := r.Header.Get(v1alpha1.HeaderProof)
	signed, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return nil, "", false
	}
	signature := signed.Signatures[0]
	if signature.Header.JSONWebKey == nil || signature.Header.ExtraHeaders[jose.HeaderType] != "dpop+jwt" {
		return nil, "", false
	}
	payload, err := signed.Verify(signature.Header.JSONWebKey)
	if err != nil {
		return nil, "", false
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil, "", false
	}
	digest := sha256.Sum256([]byte(presented))
	jti, _ := claims["jti"].(string)
	if claims["htm"] != r.Method || claims["htu"] != c.server.URL+r.URL.Path ||
		claims["ath"] != base64.RawURLEncoding.EncodeToString(digest[:]) || jti == "" || c.jtis[jti] {
		return nil, "", false
	}
	c.jtis[jti] = true
	header, err := base64.RawURLEncoding.DecodeString(strings.SplitN(proof, ".", 2)[0])
	if err != nil {
		return nil, "", false
	}
	return signature.Header.JSONWebKey, string(header), true
}

// then queues the answers the connector gives the next requests they name.
func (c *connector) then(steps ...step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.script = append(c.script, steps...)
}

// says queues the workspace's answers to the next acquires and reads, the last standing.
func (c *connector) says(answers ...answer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answers = append(c.answers, answers...)
}

// trusts sets the trust the workspace answers from now on.
func (c *connector) trusts(trust string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trust = trust
}

// lives sets the lives of the tokens issued from now on.
func (c *connector) lives(model, tool int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.modelTTL, c.toolTTL = model, tool
}

func (c *connector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func (c *connector) seen() []request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]request(nil), c.requests...)
}

func (c *connector) written() []write {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]write(nil), c.writes...)
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
