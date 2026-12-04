//go:build conformance

package server

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/require"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// The environment a run is given.
const (
	EnvBaseURL   = "CONFORMANCE_BASE_URL"
	EnvTrustFile = "CONFORMANCE_TRUST_FILE"
	EnvFixture   = "CONFORMANCE_FIXTURE"
)

var (
	baseURL string
	client  *http.Client
	fixture []string
	// clockOffset is how far the fixture has moved the server's clock, so a proof is signed for it.
	clockOffset time.Duration
)

func TestMain(m *testing.M) {
	baseURL = strings.TrimRight(os.Getenv(EnvBaseURL), "/")
	fixture = strings.Fields(os.Getenv(EnvFixture))
	trust, err := os.ReadFile(os.Getenv(EnvTrustFile))
	if baseURL == "" || len(fixture) == 0 || err != nil {
		fmt.Fprintf(os.Stderr, "%s, %s and %s name the server under test\n", EnvBaseURL, EnvTrustFile, EnvFixture)
		os.Exit(2)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust) {
		fmt.Fprintf(os.Stderr, "%s holds no PEM certificate\n", os.Getenv(EnvTrustFile))
		os.Exit(2)
	}
	client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}}
	os.Exit(m.Run())
}

// process stands in for a host's process: it holds its key and signs proofs with it.
type process struct {
	key *ecdsa.PrivateKey
}

func newProcess(t *testing.T) process {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return process{key: key}
}

// proofOptions change a proof from the one a process signs for its request.
type proofOptions struct {
	method, url, credential string
	iat                     time.Duration
	reuse                   string
	// signer signs in place of the process's key, and jwk is embedded in place of the signer's.
	signer *ecdsa.PrivateKey
	jwk    *ecdsa.PublicKey
	// typ replaces dpop+jwt, and corrupt flips a byte of the signature.
	typ     string
	corrupt bool
	// none sends no proof, and twice sends two.
	none, twice bool
}

// proof signs a proof for method and target, a URL without its query, with credential's hash.
func (p process) proof(t *testing.T, method, target, credential string, o proofOptions) string {
	t.Helper()
	if o.reuse != "" {
		return o.reuse
	}
	key, typ := p.key, jose.ContentType("dpop+jwt")
	if o.signer != nil {
		key = o.signer
	}
	if o.typ != "" {
		typ = jose.ContentType(o.typ)
	}
	options := (&jose.SignerOptions{EmbedJWK: o.jwk == nil}).WithType(typ)
	if o.jwk != nil {
		options = options.WithHeader("jwk", jose.JSONWebKey{Key: o.jwk})
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, options)
	require.NoError(t, err)
	if o.method != "" {
		method = o.method
	}
	if o.url != "" {
		target = o.url
	}
	if o.credential != "" {
		credential = o.credential
	}
	digest := sha256.Sum256([]byte(credential))
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"htm": method, "htu": target, "iat": time.Now().Add(clockOffset + o.iat).Unix(), "jti": rand.Text(),
		"ath": base64.RawURLEncoding.EncodeToString(digest[:]),
	}).Serialize()
	require.NoError(t, err)
	if o.jwk != nil {
		// Setup: the proof carries the key it was asked to, not one go-jose put in its place.
		parsed, err := jose.ParseSignedCompact(raw, []jose.SignatureAlgorithm{jose.ES256})
		require.NoError(t, err)
		embedded, ok := parsed.Signatures[0].Header.JSONWebKey.Key.(*ecdsa.PublicKey)
		require.True(t, ok && embedded.Equal(o.jwk), "the proof embeds the jwk asked for")
	}
	if o.corrupt {
		signature := strings.LastIndexByte(raw, '.') + 1
		flipped := byte('A')
		if raw[signature] == 'A' {
			flipped = 'B'
		}
		raw = raw[:signature] + string(flipped) + raw[signature+1:]
	}
	return raw
}

// answered is one call's answer.
type answered struct {
	status int
	code   v1alpha1.Code
	raw    string
	header http.Header
}

// request makes one request of the protocol as p, with credential, for path and its query. A proof's
// htu is the URL without its query (RFC 9449).
func (p process) request(t *testing.T, credential, method, path string, body any, o proofOptions) *http.Request {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(b)
	default:
		encoded, err := json.Marshal(b)
		require.NoError(t, err)
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, baseURL+path, reader)
	require.NoError(t, err)
	target, _, _ := strings.Cut(baseURL+path, "?")
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	if credential != "" && !o.none {
		request.Header.Set(v1alpha1.HeaderProof, p.proof(t, method, target, credential, o))
		if o.twice {
			request.Header.Add(v1alpha1.HeaderProof, p.proof(t, method, target, credential, proofOptions{}))
		}
	}
	return request
}

// do sends a request and reads its answer, or the error that stopped it.
func do(request *http.Request) (answered, error) {
	response, err := client.Do(request)
	if err != nil {
		return answered{}, err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return answered{status: response.StatusCode, raw: string(read), header: response.Header}, err
}

// call makes one call of the protocol as p, with credential, and answers it. A refusal must be an
// ErrorBody naming a known code (T-3).
func (p process) call(t *testing.T, credential, method, path string, body any, o proofOptions) answered {
	t.Helper()
	a, err := do(p.request(t, credential, method, path, body, o))
	require.NoError(t, err)
	return refusalOf(t, a)
}

// refusalOf reads a refusal's code into a, requiring an ErrorBody naming a known code (T-3) and, on a
// 401, the DPoP challenge naming that code (PROOF-1).
func refusalOf(t *testing.T, a answered) answered {
	t.Helper()
	if a.status < 400 {
		return a
	}
	var refusal v1alpha1.ErrorBody
	require.NoError(t, json.Unmarshal([]byte(a.raw), &refusal), "a refusal is ErrorBody (T-3): %s", a.raw)
	require.Contains(t, v1alpha1.Codes, refusal.Error, "a refusal names a known code (T-3)")
	a.code = refusal.Error
	if a.status == http.StatusUnauthorized {
		challenge := a.header.Get(v1alpha1.HeaderAuthenticate)
		require.True(t, strings.HasPrefix(challenge, "DPoP "), "a 401 challenges DPoP (PROOF-1): %q", challenge)
		require.Contains(t, challenge, fmt.Sprintf(`error="%s"`, refusal.Error), "the challenge names the code (PROOF-1)")
		require.Contains(t, challenge, `algs="ES256"`, "the challenge names ES256 (PROOF-1)")
	}
	return a
}

// host is one host instance the fixture started, of a namespace of its own, with its credential and
// its process.
type host struct {
	namespace, instance, credential string
	process                         process
}

var hosts atomic.Int32

// newHost starts a host instance of a namespace of its own, and answers it.
func newHost(t *testing.T) *host {
	t.Helper()
	h := &host{namespace: fmt.Sprintf("conformance-%d", hosts.Add(1)), process: newProcess(t)}
	h.instance = instanceOf(t, "host", h.namespace)
	h.credential = credential(t, h.instance)
	return h
}

func (h *host) call(t *testing.T, method, path string, body any) answered {
	t.Helper()
	return h.process.call(t, h.credential, method, path, body, proofOptions{})
}

// assignment reads the host's assignment with the query given, as name and value pairs.
func (h *host) assignment(t *testing.T, query ...string) answered {
	t.Helper()
	return h.call(t, http.MethodGet, assignmentPath(query...), nil)
}

// current reads the host's assignment at once and requires it answered.
func (h *host) current(t *testing.T) v1alpha1.Assignment {
	t.Helper()
	a := h.assignment(t)
	require.Equal(t, http.StatusOK, a.status, a.raw)
	return assignmentOf(t, a)
}

// held starts a read of the host's assignment after cursor, held up to wait seconds, and answers the
// channel its answer arrives on with how long it took.
func (h *host) held(t *testing.T, cursor string, wait int) <-chan heldAnswer {
	t.Helper()
	request := h.process.request(t, h.credential, http.MethodGet,
		assignmentPath(v1alpha1.QueryAfter, cursor, v1alpha1.QueryWait, fmt.Sprint(wait)), nil, proofOptions{})
	answers := make(chan heldAnswer, 1)
	go func() {
		start := time.Now()
		a, err := do(request)
		answers <- heldAnswer{answered: a, err: err, took: time.Since(start)}
	}()
	return answers
}

type heldAnswer struct {
	answered
	err  error
	took time.Duration
}

// within requires the held read's answer within d, and answers it.
func within(t *testing.T, answers <-chan heldAnswer, d time.Duration) heldAnswer {
	t.Helper()
	select {
	case a := <-answers:
		require.NoError(t, a.err)
		a.answered = refusalOf(t, a.answered)
		return a
	case <-time.After(d):
		require.FailNow(t, "the held read is not answered", "within %v", d)
		return heldAnswer{}
	}
}

func assignmentPath(query ...string) string {
	if len(query) == 0 {
		return v1alpha1.AssignmentPath
	}
	pairs := []string{}
	for i := 0; i+1 < len(query); i += 2 {
		pairs = append(pairs, query[i]+"="+query[i+1])
	}
	return v1alpha1.AssignmentPath + "?" + strings.Join(pairs, "&")
}

func assignmentOf(t *testing.T, a answered) v1alpha1.Assignment {
	t.Helper()
	var answer v1alpha1.Assignment
	require.NoError(t, json.Unmarshal([]byte(a.raw), &answer), a.raw)
	return answer
}

// report reports the bot's availability as the host.
func (h *host) report(t *testing.T, name string, body any) answered {
	t.Helper()
	return h.call(t, http.MethodPut, v1alpha1.BotsPath+name+v1alpha1.AvailabilitySuffix, body)
}

// task reports one task of the bot as the host.
func (h *host) task(t *testing.T, name, id string, body any) answered {
	t.Helper()
	return h.call(t, http.MethodPut, v1alpha1.BotsPath+name+v1alpha1.TasksSegment+id, body)
}

// activity is the bot's activity as the place keeps it (TASK-4).
func (h *host) activity(t *testing.T, name string) daemon.Activity {
	t.Helper()
	var a daemon.Activity
	fixtureJSON(t, &a, "activity", h.instance, name)
	return a
}

// assign has the place assign the bot to the host, with the fixture's arguments args.
func (h *host) assign(t *testing.T, name string, args ...string) {
	t.Helper()
	run(t, append([]string{"assign", h.instance, name}, args...)...)
}

// availability is the bot's availability as the place writes it (REP-3).
func (h *host) availability(t *testing.T, name string) availability {
	t.Helper()
	var a availability
	fixtureJSON(t, &a, "availability", h.instance, name)
	return a
}

type availability struct {
	Available          bool   `json:"available"`
	Reason             string `json:"reason"`
	ObservedGeneration int64  `json:"observedGeneration"`
	Message            string `json:"message"`
}

// run runs one fixture subcommand, and answers what it printed. A fixture that cannot model the
// subcommand at its place prints {"cannotModel": <why>}, and the case skips with that reason.
func run(t *testing.T, args ...string) []byte {
	t.Helper()
	command := exec.Command(fixture[0], append(slices.Clone(fixture[1:]), args...)...) //nolint:gosec
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	require.NoError(t, err, "fixture %v: %s", args, stderr.String())
	var cannot struct {
		CannotModel string `json:"cannotModel"`
	}
	if json.Unmarshal(out, &cannot) == nil && cannot.CannotModel != "" {
		t.Skipf("the fixture cannot model %v: %s", args, cannot.CannotModel)
	}
	return out
}

// advanceClock moves the server's clock, for proofs and the age of reports, by d.
func advanceClock(t *testing.T, d time.Duration) {
	t.Helper()
	run(t, "clock", "--advance", d.String())
	clockOffset += d
}

// limits are the server's limits, as the fixture reports them (LIMIT-1).
type limits struct {
	InstanceBurst        int `json:"instanceBurst"`
	InstanceEverySeconds int `json:"instanceEverySeconds"`
}

func serverLimits(t *testing.T) limits {
	t.Helper()
	var l limits
	fixtureJSON(t, &l, "limits")
	require.Positive(t, l.InstanceBurst)
	return l
}

func fixtureJSON(t *testing.T, into any, args ...string) {
	t.Helper()
	require.NoError(t, json.Unmarshal(run(t, args...), into))
}

func instanceOf(t *testing.T, args ...string) string {
	t.Helper()
	var answer struct {
		Instance string `json:"instance"`
	}
	fixtureJSON(t, &answer, args...)
	require.NotEmpty(t, answer.Instance)
	return answer.Instance
}

func credential(t *testing.T, args ...string) string {
	t.Helper()
	var answer struct {
		Credential string `json:"credential"`
	}
	fixtureJSON(t, &answer, append([]string{"credential"}, args...)...)
	require.NotEmpty(t, answer.Credential)
	return answer.Credential
}
