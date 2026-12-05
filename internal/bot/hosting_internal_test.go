package bot

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	bottoken "github.com/garamsh/garam-bot/api/bot-token/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

// hostingStandIn is a TLS server that records each request and answers what answer says, 204 where it
// is nil. It stands in where a test needs an answer the reference does not give on demand.
type hostingStandIn struct {
	server                *httptest.Server
	trust, credentialFile string
	answer                func(w http.ResponseWriter, r *http.Request)

	mu  sync.Mutex
	got []received
}

type received struct {
	method, path, query, body string
	header                    http.Header
}

func startStandIn(t *testing.T) *hostingStandIn {
	t.Helper()
	s := &hostingStandIn{}
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.got = append(s.got, received{r.Method, r.URL.Path, r.URL.RawQuery, string(body), r.Header.Clone()})
		answer := s.answer
		s.mu.Unlock()
		if answer == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		answer(w, r)
	}))
	t.Cleanup(s.server.Close)
	dir := t.TempDir()
	s.trust, s.credentialFile = filepath.Join(dir, "ca.pem"), filepath.Join(dir, "credential")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.server.Certificate().Raw})
	require.NoError(t, os.WriteFile(s.trust, certificate, 0o600))
	require.NoError(t, os.WriteFile(s.credentialFile, []byte("credential-1\n"), 0o600))
	return s
}

func (s *hostingStandIn) requests() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

// pathed is the requests of path.
func (s *hostingStandIn) pathed(path string) []received {
	return slices.DeleteFunc(s.requests(), func(r received) bool { return r.path != path })
}

// fakeClock records each wait and moves its own time by it.
type fakeClock struct {
	mu    sync.Mutex
	at    time.Time
	waits []time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.waits = append(c.waits, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (s *hostingStandIn) client(t *testing.T, clock *fakeClock) *hostingClient {
	t.Helper()
	client, err := newHostingClient(Options{
		HostingURL: s.server.URL, HostingTrustFile: s.trust, HostingCredentialFile: s.credentialFile,
		Now: clock.now, Sleep: clock.sleep,
	})
	require.NoError(t, err)
	return client
}

// proofOf verifies r's proof by the key it carries, and answers that key's x and the claims.
func proofOf(t *testing.T, r received) (string, map[string]any) {
	t.Helper()
	signed, err := jose.ParseSignedCompact(r.header.Get(hosting.HeaderProof), []jose.SignatureAlgorithm{jose.ES256})
	require.NoError(t, err)
	key := signed.Signatures[0].Header.JSONWebKey
	require.NotNil(t, key)
	require.True(t, key.IsPublic(), "the proof carries the private key")
	payload, err := signed.Verify(key)
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(payload, &claims))
	encoded, err := key.MarshalJSON()
	require.NoError(t, err)
	return string(encoded), claims
}

func TestHostingClient_ProvesEachRequestWithTheHostsOwnKeyAndTheCredentialReadAgain(t *testing.T) {
	s := startStandIn(t)
	s.answer = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"cursor":"1","namespace":"game-team","bots":[]}`))
	}
	clock := &fakeClock{at: time.Now()}
	client := s.client(t, clock)

	_, err := client.assignment(t.Context(), "")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(s.credentialFile, []byte("credential-2\n"), 0o600))
	_, err = client.assignment(t.Context(), "1")
	require.NoError(t, err)
	_, err = s.client(t, clock).assignment(t.Context(), "")
	require.NoError(t, err)

	got := s.requests()
	require.Len(t, got, 3)
	assert.Equal(t, "Bearer credential-1", got[0].header.Get("Authorization"))
	assert.Equal(t, "Bearer credential-2", got[1].header.Get("Authorization"), "CRED-1")
	assert.Equal(t, "wait=50", got[0].query)
	assert.Equal(t, "after=1&wait=50", got[1].query)
	first, firstClaims := proofOf(t, got[0])
	second, secondClaims := proofOf(t, got[1])
	other, _ := proofOf(t, got[2])
	assert.Equal(t, first, second, "one key for the host's life")
	assert.NotEqual(t, first, other, "KEY-1: the key is made at start")
	assert.Equal(t, http.MethodGet, secondClaims["htm"])
	assert.Equal(t, s.server.URL+hosting.AssignmentPath, secondClaims["htu"], "PROOF-1: without the query")
	assert.NotEqual(t, firstClaims["jti"], secondClaims["jti"])
	assert.NotEmpty(t, secondClaims["ath"])
	assert.NotEqual(t, firstClaims["ath"], secondClaims["ath"])
	_, err = base64.RawURLEncoding.DecodeString(secondClaims["ath"].(string))
	assert.NoError(t, err)
}

func TestHostingClient_TrustsItsFileAloneAndFollowsNoRedirect(t *testing.T) {
	s, elsewhere := startStandIn(t), startStandIn(t)
	s.answer = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.server.URL+"/taken", http.StatusTemporaryRedirect)
	}
	client := s.client(t, &fakeClock{})
	require.Error(t, client.put(t.Context(), "/report", hosting.Report{}))
	assert.Empty(t, elsewhere.requests(), "a redirect carries the credential nowhere")

	require.NoError(t, os.WriteFile(s.trust, []byte("no certificate"), 0o600))
	before := len(s.requests())
	require.Error(t, client.put(t.Context(), "/report", hosting.Report{}))
	assert.Len(t, s.requests(), before)

	_, err := newHostingClient(Options{HostingURL: "http://hosting.test", HostingTrustFile: "t", HostingCredentialFile: "c"})
	assert.Error(t, err, "T-1: https alone")
}

func TestHostingClient_WaitsAfterA401AndForARetryAfter(t *testing.T) {
	s := startStandIn(t)
	answers := []struct {
		status     int
		retryAfter string
	}{{401, ""}, {401, ""}, {204, ""}, {204, ""}, {429, "5"}, {204, ""}, {503, "3600"}, {204, ""}, {204, ""}}
	s.answer = func(w http.ResponseWriter, _ *http.Request) {
		next := answers[len(s.requests())-1]
		if next.retryAfter != "" {
			w.Header().Set(hosting.HeaderRetryAfter, next.retryAfter)
		}
		w.WriteHeader(next.status)
	}
	clock := &fakeClock{at: time.Now()}
	client := s.client(t, clock)
	var waited [][]time.Duration
	for range answers {
		before := len(clock.waits)
		_ = client.put(t.Context(), "/report", hosting.Report{})
		waited = append(waited, slices.Clone(clock.waits[before:]))
	}
	assert.Equal(t, "[[] [1s] [2s] [] [] [5s] [] [1m0s] []]", fmt.Sprint(waited), "AUTH-2 and REN-1")
}

func newTestReports(t *testing.T, client *hostingClient) *reports {
	t.Helper()
	r := newReports(t.Context(), client, Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now})
	t.Cleanup(r.close)
	return r
}

func TestReports_SendsABotsTasksInOrderRepeatingOnlyWhatTask3Repeats(t *testing.T) {
	for status, repeated := range map[int]bool{
		401: true, 429: true, 500: true, 503: true, 400: false, 403: false, 404: false,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := startStandIn(t)
			s.answer = func(w http.ResponseWriter, _ *http.Request) {
				if len(s.requests()) == 1 {
					w.WriteHeader(status)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
			member := newTestReports(t, s.client(t, &fakeClock{at: time.Now()})).member("mira")
			member.TaskStarted("from Ada")
			member.TaskEnded(TaskDone, []TaskLink{{URL: "https://work.test/1", Title: "one"}})

			want := 2
			if repeated {
				want = 3
			}
			require.Eventually(t, func() bool { return len(s.requests()) == want }, 5*time.Second, time.Millisecond)
			time.Sleep(20 * time.Millisecond)
			got := s.requests()
			require.Len(t, got, want)
			if repeated {
				assert.Equal(t, got[0].body, got[1].body)
				assert.Equal(t, got[0].path, got[1].path)
			}
			started, ended := got[0], got[len(got)-1]
			assert.Equal(t, started.path, ended.path, "TASK-2: one task")
			assert.True(t, strings.HasPrefix(started.path, hosting.BotsPath+"mira"+hosting.TasksSegment))
			assert.JSONEq(t, `{"summary":"from Ada"}`, started.body)
			assert.JSONEq(t, `{"summary":"from Ada","outcome":"done","links":[{"url":"https://work.test/1","title":"one"}]}`, ended.body)

			member.TaskStarted("from Bo")
			require.Eventually(t, func() bool { return len(s.requests()) == want+1 }, 5*time.Second, time.Millisecond)
			assert.NotEqual(t, started.path, s.requests()[want].path, "TASK-1: a new identifier for each task")
		})
	}
}

func TestReports_SendsABotsAvailabilityOnEachChangeAndAgainWithin30Seconds(t *testing.T) {
	s := startStandIn(t)
	waits, tick := make(chan time.Duration, 16), make(chan struct{})
	client := s.client(t, &fakeClock{at: time.Now()})
	client.sleep = func(ctx context.Context, d time.Duration) error {
		waits <- d
		select {
		case <-tick:
		case <-ctx.Done():
		}
		return ctx.Err()
	}
	member := newTestReports(t, client).member("mira")
	path := availabilityPath("mira")
	sent := func(n int) func() bool { return func() bool { return len(s.pathed(path)) == n } }

	member.available(Availability{Reason: AvailabilityStarting}, 1)
	require.Eventually(t, sent(1), 5*time.Second, time.Millisecond)
	assert.LessOrEqual(t, <-waits, hosting.ReportEvery)
	member.available(Availability{Reason: AvailabilityStarting}, 1)
	time.Sleep(20 * time.Millisecond)
	assert.Len(t, s.pathed(path), 1, "an unchanged availability is not sent at once")

	tick <- struct{}{}
	require.Eventually(t, sent(2), 5*time.Second, time.Millisecond)
	<-waits
	member.available(Availability{Available: true, Reason: "Available"}, 1)
	require.Eventually(t, sent(3), 5*time.Second, time.Millisecond)
	assert.Contains(t, s.pathed(path)[2].body, `"available":true`)

	<-waits
	member.unassigned()
	tick <- struct{}{}
	time.Sleep(20 * time.Millisecond)
	assert.Len(t, s.pathed(path), 3, "a bot no longer assigned is not reported")
}

func assignedBot(name, role string) json.RawMessage {
	return json.RawMessage(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"` + name +
		`","namespace":"game-team","generation":1},"spec":{"persona":{"role":"` + role +
		`"},"agent":{"harness":"claude-code"}}}`)
}

func TestAssign_RunsAPartForEachAssignedBotAndRestartsOnlyAChangedOne(t *testing.T) {
	s := startStandIn(t)
	reports := newTestReports(t, s.client(t, &fakeClock{at: time.Now()}))
	h := &host{options: Options{
		StatusFile: filepath.Join(t.TempDir(), "status.json"), HeartbeatInterval: 10 * time.Millisecond,
		Now: time.Now, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, slots: map[string]*slot{}, awaiting: true}
	// What makes the key of each part of mira, in the order the parts started.
	var keys []func() (*ecdsa.PrivateKey, error)
	h.prepare = func(part *service, bot *v1alpha1.Bot) {
		hostedPart(reports, func() bool { return false })(part, bot)
		if bot.Name == "mira" {
			keys = append(keys, part.newKey)
		}
	}
	h.failed = func(name string, generation int64, reason Reason, message string) {
		reports.member(name).report(unavailable(string(reason), generation, message, time.Now()))
	}
	t.Cleanup(h.stopAll)
	assign := func(bots ...hosting.AssignedBot) {
		h.assign(t.Context(), hosting.Assignment{Cursor: "c", Namespace: "game-team", Bots: bots}, reports)
	}
	slotOf := func(name string) *slot {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.slots[name]
	}
	mira := hosting.AssignedBot{Bot: assignedBot("mira", "Lead")}
	noor := hosting.AssignedBot{Bot: assignedBot("noor", "Artist")}

	assign(mira, noor)
	first := slotOf("mira")
	require.NotNil(t, first)
	require.NotNil(t, slotOf("noor"))

	var reordered map[string]any
	require.NoError(t, json.Unmarshal(mira.Bot, &reordered))
	rewritten, err := json.Marshal(reordered)
	require.NoError(t, err)
	assign(hosting.AssignedBot{Bot: rewritten, Drain: true})
	assert.Same(t, first, slotOf("mira"), "ASSIGN-3: a change of drain alone restarts no part")
	assert.True(t, drainSet(reports.member("mira").drain), "DRAIN-1")
	assert.Nil(t, slotOf("noor"), "ASSIGN-3: a Bot that left")
	assign(mira)
	assert.False(t, drainSet(reports.member("mira").drain), "DRAIN-1: taken again")
	assert.Same(t, first, slotOf("mira"))

	bound := mira
	bound.Binding = json.RawMessage(`{"controller":"game"}`)
	assign(bound)
	second := slotOf("mira")
	assert.NotSame(t, first, second, "ASSIGN-3: a changed binding")
	changed := bound
	changed.Bot = assignedBot("mira", "Director")
	assign(changed)
	assert.NotSame(t, second, slotOf("mira"), "ASSIGN-3: a changed bot")
	require.Len(t, keys, 3)
	original, err := keys[0]()
	require.NoError(t, err)
	restarted, err := keys[2]()
	require.NoError(t, err)
	assert.Same(t, original, restarted, "a part started again keeps its Bot's key, which the server pinned")

	assign(hosting.AssignedBot{Bot: json.RawMessage(strings.Replace(string(mira.Bot), "game-team", "other-team", 1))})
	assert.Equal(t, string(ReasonBotInvalid), slotOf("mira").State)
	require.Eventually(t, func() bool {
		got := s.pathed(availabilityPath("mira"))
		return len(got) > 0 && strings.Contains(got[len(got)-1].body, `"reason":"BotInvalid"`)
	}, 5*time.Second, time.Millisecond)
}

func TestHostedPart_GivesAPartItsNameThePCFactAndTheBotsReportsAndDrain(t *testing.T) {
	reports := newTestReports(t, startStandIn(t).client(t, &fakeClock{}))
	for _, pc := range []bool{true, false} {
		part := &service{}
		hostedPart(reports, func() bool { return pc })(part, &v1alpha1.Bot{ObjectMeta: metav1.ObjectMeta{Name: "mira"}})
		assert.Equal(t, "mira", part.botHeader)
		assert.Equal(t, pc, part.userLogin, "PLACE-1")
		require.NotNil(t, part.options.TaskHooks)
		tasks, drain := part.options.TaskHooks(BotRef{})
		assert.Same(t, reports.member("mira"), tasks)
		assert.Same(t, reports.member("mira").drain, drain)
		assert.NotNil(t, part.available)
	}
}

func TestHostsRequestsNameTheirBot(t *testing.T) {
	for _, name := range []string{"mira", ""} {
		s := startStandIn(t)
		s.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
		key, err := NewKey()
		require.NoError(t, err)
		token, err := NewTokenSource(s.server.URL, s.trust, s.credentialFile, key, time.Now, nil)
		require.NoError(t, err)
		token.bot = name
		space, err := NewWorkspace(WorkspaceConfig{
			URL: s.server.URL, TrustFile: s.trust, CredentialFile: s.credentialFile, Attachment: "work", Key: key, Bot: name,
		})
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Add(2)
		go func() { defer running.Done(); token.Run(ctx, func(error) {}) }()
		go func() { defer running.Done(); space.Run(ctx, func(error) {}) }()
		both := func() bool {
			var tokens, spaces bool
			for _, r := range s.requests() {
				tokens = tokens || r.path == tokenPath
				spaces = spaces || strings.HasPrefix(r.path, access.WorkspacesPath)
			}
			return tokens && spaces
		}
		require.Eventually(t, both, 5*time.Second, time.Millisecond)
		cancel()
		running.Wait()
		for _, r := range s.requests() {
			header := bottoken.HeaderBot
			if r.path != tokenPath {
				header = access.HeaderBot
			}
			assert.Equal(t, name, r.header.Get(header), r.path)
		}
	}
}

func drainSet(d *Drain) bool {
	set, _ := d.state()
	return set
}
