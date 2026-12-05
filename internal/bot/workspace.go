package bot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// ModelTokenPath is the workspace's model token file (interface 2's MODEL-1).
const ModelTokenPath = access.TokenDir + "model/token"

// ModelTrustPath is the workspace's file of the roots the model gateway's certificate is verified
// against (interface 7's TRUST-2, interface 2's MODEL-2).
const ModelTrustPath = access.TokenDir + "model/trust.pem"

// ToolTokenPath is the workspace's token file of the tool named tool (interface 2's TOOL-1).
func ToolTokenPath(tool string) string { return access.TokenDir + "tools/" + tool + "/token" }

// ServiceTokenPath is the workspace's token file of the service named service (interface 2's SVC-1).
func ServiceTokenPath(service string) string { return agent.ServiceTokenDir + service + "/token" }

// ToolTrustPath is the workspace's file of the roots the tool proxy's certificate is verified against
// for the tool named tool, where the place gives that tool's trust (interface 7's TRUST-2).
func ToolTrustPath(tool string) string { return access.TokenDir + "tools/" + tool + "/trust.pem" }

// renewEvery bounds how long the token files the process wrote stand before it writes them again, so
// none is more than an hour old (interface 2's CRED-1, ADR 0043 decision 7).
const renewEvery = 40 * time.Minute

// WorkspaceConfig is what a Workspace reaches its connector with.
type WorkspaceConfig struct {
	// URL is the connector's base URL, and TrustFile the certificates it is trusted by, read again as
	// they change (T-1).
	URL       string
	TrustFile string
	// CredentialFile holds the place's credential of interface 7's audience, read again for each
	// request (CRED-1).
	CredentialFile string
	// SubjectDir holds the bot's own token for each federated tool, a file named by the tool, read
	// again for each session tokens call (TOK-1). Empty, the call carries no subject.
	SubjectDir string
	// Bot is the name a host's requests carry in Garam-Bot (BOT-2), empty for a host of one.
	Bot string
	// UserLogin has the session use the user's own login for the model, so it needs no model token.
	UserLogin bool
	// Attachment is the Bot's attachment whose workspace is driven.
	Attachment string
	// Key is the process's key, which every proof is signed with (KEY-1).
	Key *ecdsa.PrivateKey
	// Services are the services the Bot's declaration names in permissions.services.
	Services []v1alpha1.ServicePermission
	// Identity exchanges the bot's controller token for each service's token. Nil, the Bot runs under
	// no controller binding, and every service is held unavailable.
	Identity ServiceExchanger
	Now      func() time.Time
	// Sleep waits d, or until ctx ends, and answers ctx's error then. Time's own where nil.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Workspace drives the Bot's workspace at its place's connector through interface 7: it acquires it
// until it runs, writes the adapter's and the session's tokens into it, writes them again before they
// age past CRED-1 and after every acquire, and dials the adapter. No token, credential or proof reaches
// a log line, an error or the status.
type Workspace struct {
	cfg   WorkspaceConfig
	base  string
	trust placeTrust

	// reacquire wakes Run to acquire again, a call having found the workspace not running, and rewrite
	// wakes it to write the tokens again, the adapter having refused them.
	reacquire chan struct{}
	rewrite   chan struct{}

	// authMu guards authWait, the wait before the next request while the last was answered 401
	// (AUTH-2), and zero once one was not.
	authMu   sync.Mutex
	authWait time.Duration

	mu        sync.Mutex
	client    *http.Client
	tlsConfig *tls.Config
	// adapter is the adapter's token last written, and writing the one a write under way, or one whose
	// answer was lost, carries.
	adapter string
	writing string
	// rewriteDue is a Rewrite the wait took and the next pass has not yet answered.
	rewriteDue bool
	answer     access.Workspace
	// ready is set once the session's tokens are written after the latest acquire.
	ready  bool
	status WorkspaceStatus
	// held names, for each service no session presents, the reason (interface 1's SVC-2).
	held map[string]string

	// serviceRetry is the wait before a failed exchange is made again. Run's goroutine alone holds it.
	serviceRetry backoff
}

// WorkspaceStatus is what the status file says of the workspace: its phase and reason as the connector
// last answered, whether its session waits for the place's gateway, when its tokens were last written,
// and the code of the latest refusal, never its content.
type WorkspaceStatus struct {
	Attachment        string          `json:"attachment"`
	Phase             workspace.Phase `json:"phase,omitempty"`
	Reason            string          `json:"reason,omitempty"`
	WaitingForGateway bool            `json:"waitingForGateway,omitempty"`
	TokensWrittenAt   time.Time       `json:"tokensWrittenAt,omitzero"`
	Refusal           string          `json:"refusal,omitempty"`
	Services          []ServiceStatus `json:"services,omitempty"`
}

// NewWorkspace returns a Workspace reaching the connector under cfg.
func NewWorkspace(cfg WorkspaceConfig) (*Workspace, error) {
	if cfg.TrustFile == "" || cfg.CredentialFile == "" || cfg.Key == nil || cfg.Attachment == "" {
		return nil, errors.New("a workspace needs the connector's trust file, a credential file, the key and an attachment")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	w := &Workspace{
		cfg: cfg, base: strings.TrimRight(cfg.URL, "/") + access.WorkspacesPath + url.PathEscape(cfg.Attachment),
		trust: placeTrust{file: cfg.TrustFile}, reacquire: make(chan struct{}, 1),
		rewrite: make(chan struct{}, 1),
		status:  WorkspaceStatus{Attachment: cfg.Attachment},
		held:    map[string]string{},
	}
	w.holdServices()
	return w, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Status answers the workspace's status.
func (w *Workspace) Status() WorkspaceStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	status := w.status
	status.Services = slices.Clone(status.Services)
	return status
}

// Session answers the model gateway and the tools the workspace reaches, as acquire last answered them,
// and whether the workspace runs with the session's tokens written, so a session can be opened on it.
func (w *Workspace) Session() (access.Workspace, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.answer, w.ready
}

// AdapterTokens answers the adapter's token last written into the workspace (interface 2's AUTH-1), and
// the one a write under way carries, or one whose write's answer was lost: the adapter holds either.
// Both are empty before the first write.
func (w *Workspace) AdapterTokens() (written, writing string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.adapter, w.writing
}

// Rewrite wakes Run to write the workspace's tokens again at once, rather than when they are due.
func (w *Workspace) Rewrite() {
	select {
	case w.rewrite <- struct{}{}:
	default:
	}
}

// Run acquires the workspace and keeps its tokens written until ctx ends. A failure leaves it running:
// report receives it, and it is retried after a back-off from 1 second, doubling to 60, or after the
// Retry-After the connector answers (REN-1). A 401 waits as AUTH-2 says, before the next request.
func (w *Workspace) Run(ctx context.Context, report func(error)) {
	retry := backoff{}
	acquired := false
	for ctx.Err() == nil {
		renewIn, err := w.pass(ctx, &acquired, report)
		var refused *refusal7
		isRefusal := errors.As(err, &refused)
		switch {
		case err == nil:
			retry.reset()
			if w.wait(ctx, renewIn) {
				acquired = false
			}
			continue
		case ctx.Err() != nil:
			return
		case isRefusal && (refused.Code == access.CodeNotRunning || refused.Code == access.CodeNotFound):
			acquired = false
		case isRefusal && refused.Code == access.CodeWaitingForGateway:
			// The adapter's token is written, and the session waits for the place's issuer.
		default:
			report(err)
		}
		if isRefusal && refused.Status == http.StatusUnauthorized {
			continue // AUTH-2 waits before the next request.
		}
		if w.cfg.Sleep(ctx, retry.next(err)) != nil {
			return
		}
	}
}

// pass acquires the workspace where it is not acquired, and writes a fresh adapter token after every
// acquire, since one that started or recovered the workspace left no token in it (WS-1), and after a
// Rewrite, whether or not the session's tokens can be issued. It then writes the session's tokens, and
// answers how long they stand.
func (w *Workspace) pass(ctx context.Context, acquired *bool, report func(error)) (time.Duration, error) {
	if rewrite := w.rewriteAsked(); !*acquired || rewrite {
		if !*acquired {
			// A call that found the workspace not running before this acquire asks for nothing more.
			select {
			case <-w.reacquire:
			default:
			}
			w.setReady(false)
			if err := w.acquire(ctx); err != nil {
				return 0, err
			}
		}
		adapter, files, _, err := tokenFiles(nil, access.Workspace{}, false)
		if err != nil {
			return 0, err
		}
		if err := w.write(ctx, adapter, files); err != nil {
			return 0, err
		}
		*acquired = true
	}
	stand, err := w.writeTokens(ctx, report)
	if err == nil {
		w.setReady(true)
	}
	return stand, err
}

// rewriteAsked answers whether Rewrite was called since the last pass that answered it.
func (w *Workspace) rewriteAsked() bool {
	select {
	case <-w.rewrite:
		return true
	default:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	asked := w.rewriteDue
	w.rewriteDue = false
	return asked
}

func (w *Workspace) setReady(ready bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ready = ready
}

// wait waits until the tokens are due again or Rewrite is called, and answers true where a call found
// the workspace not running first.
func (w *Workspace) wait(ctx context.Context, d time.Duration) bool {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	woken := make(chan bool, 1)
	go func() {
		select {
		case <-w.reacquire:
			woken <- true
			cancel()
		case <-w.rewrite:
			w.mu.Lock()
			w.rewriteDue = true
			w.mu.Unlock()
			woken <- false
			cancel()
		case <-waitCtx.Done():
			woken <- false
		}
	}()
	_ = w.cfg.Sleep(waitCtx, d)
	cancel()
	return <-woken
}

// backoff is a failed pass's wait: from 1 second, doubling to 60, or the Retry-After the connector
// answered, at least that long and at most 60 seconds (REN-1).
type backoff struct{ wait time.Duration }

func (b *backoff) next(err error) time.Duration {
	if b.wait == 0 {
		b.wait = firstWait
	}
	next := b.wait
	b.wait = min(b.wait*2, lastWait)
	var refused *refusal7
	if errors.As(err, &refused) && refused.retryAfter > 0 {
		next = min(max(next, refused.retryAfter), lastWait)
	}
	return next
}

func (b *backoff) reset() { b.wait = 0 }

// acquire acquires the workspace until it runs (WS-1), reading it again no sooner than the
// Retry-After a pending answer carries, or after a back-off from 1 second doubling to 60 where it
// carries none (WS-3). A stopped or failed workspace is acquired again, which starts or recovers it.
func (w *Workspace) acquire(ctx context.Context) error {
	method := http.MethodPut
	pending := backoff{}
	for {
		answer, header, err := w.call(ctx, method, "", nil)
		if err != nil {
			return err
		}
		var ws access.Workspace
		if err := json.Unmarshal(answer, &ws); err != nil {
			return errors.New("the connector answered no workspace")
		}
		phase := knownPhase(ws.Phase)
		w.mu.Lock()
		w.status.Phase, w.status.Reason = phase, ws.Reason
		w.answer = ws
		w.mu.Unlock()
		var wait time.Duration
		switch phase {
		case workspace.PhaseRunning:
			return nil
		case workspace.PhasePending:
			method = http.MethodGet
			wait = pendingWait(header, &pending)
		default:
			method = http.MethodPut
			wait = pending.next(nil)
		}
		if err := w.cfg.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// pendingWait is how long a pending workspace is waited before it is read again: its Retry-After, or
// the next of a back-off where it carries none (WS-3).
func pendingWait(header http.Header, pending *backoff) time.Duration {
	if seconds, err := strconv.Atoi(header.Get(access.HeaderRetryAfter)); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return pending.next(nil)
}

// knownPhase reads a phase the client does not know as unknown (VER-2).
func knownPhase(phase workspace.Phase) workspace.Phase {
	switch phase {
	case workspace.PhasePending, workspace.PhaseRunning, workspace.PhaseStopped, workspace.PhaseFailed:
		return phase
	default:
		return workspace.PhaseUnknown
	}
}

// writeTokens writes the tokens the session needs and asks the place for those alone: the model's
// unless the session uses the user's login, and each tool's. Needing none, it makes no session tokens
// call.
//
// It reads the workspace, obtains the session's tokens, and writes them with a fresh adapter token and
// the model's and the tools' trust as that read answered it (TOK-2, TRUST-2). So a root the gateway or
// the tool proxy takes on reaches the workspace within one renewal. It answers how long they stand
// before
// they are written again: 40 minutes, or two thirds of the shortest token's life where that is sooner.
// The service tokens are written with them. A failed exchange writes no file for its service, is
// reported, and brings the next write forward by a back-off; it holds no other token back.
func (w *Workspace) writeTokens(ctx context.Context, report func(error)) (time.Duration, error) {
	read, _, err := w.call(ctx, http.MethodGet, "", nil)
	if err != nil {
		return 0, err
	}
	var space access.Workspace
	if err := json.Unmarshal(read, &space); err != nil {
		return 0, errors.New("the connector answered no workspace")
	}
	if err := access.CheckTrust(space.Model.Trust); err != nil {
		return 0, fmt.Errorf("the connector answered a model trust TRUST-1 does not take: %w", err)
	}
	for _, tool := range space.Tools {
		if err := access.CheckTrust(tool.Trust); err != nil {
			return 0, fmt.Errorf("the connector answered a trust of the tool %q TRUST-1 does not take: %w", tool.Name, err)
		}
	}
	w.mu.Lock()
	w.answer = space
	w.mu.Unlock()
	var tokens *access.SessionTokens
	if !w.cfg.UserLogin || len(space.Tools) > 0 {
		if tokens, err = w.sessionTokens(ctx, space.Tools); err != nil {
			return 0, err
		}
	} else {
		w.mu.Lock()
		w.status.WaitingForGateway = false
		w.mu.Unlock()
	}
	adapter, files, stand, err := tokenFiles(tokens, space, !w.cfg.UserLogin)
	if err != nil {
		return 0, err
	}
	if tokens == nil {
		stand = renewEvery
	}
	serviceFiles, serviceStand, serviceErr := w.exchangeServices(ctx)
	if err := w.write(ctx, adapter, append(files, serviceFiles...)); err != nil {
		return 0, err
	}
	if serviceStand > 0 {
		stand = min(stand, serviceStand)
	}
	if serviceErr == nil {
		w.serviceRetry.reset()
		return stand, nil
	}
	report(serviceErr)
	// Nothing a retry changes: the endpoint is asked again with the next write.
	if errors.Is(serviceErr, ErrEndpointRefused) {
		return stand, nil
	}
	retry := w.serviceRetry.next(serviceErr)
	var asked waitError
	if errors.As(serviceErr, &asked) {
		retry = min(max(retry, asked.after), lastWait)
	}
	return min(stand, retry), nil
}

// sessionTokens makes the session tokens call for tools, and keeps whether the place's gateway is
// waited for.
func (w *Workspace) sessionTokens(ctx context.Context, tools []access.Tool) (*access.SessionTokens, error) {
	body, err := w.subjects(tools)
	if err != nil {
		return nil, err
	}
	answer, _, err := w.call(ctx, http.MethodPost, access.TokensSuffix, body)
	var refused *refusal7
	waiting := errors.As(err, &refused) && refused.Code == access.CodeWaitingForGateway
	w.mu.Lock()
	w.status.WaitingForGateway = waiting
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var tokens access.SessionTokens
	if err := json.Unmarshal(answer, &tokens); err != nil {
		return nil, errors.New("the connector answered no session tokens")
	}
	return &tokens, nil
}

// subjects are the session tokens call's body: for each tool the workspace names federated, the bot's
// own token for its audience, read from SubjectDir under the tool's name (TOK-1). A tool whose file is
// absent or empty has no subject, and the connector answers it waiting. With none, the call carries no
// body. A subject reaches no error.
func (w *Workspace) subjects(tools []access.Tool) ([]byte, error) {
	if w.cfg.SubjectDir == "" {
		return nil, nil
	}
	subjects := map[string]string{}
	for _, tool := range tools {
		if tool.Federated == nil || !filepath.IsLocal(tool.Name) || filepath.Base(tool.Name) != tool.Name {
			continue
		}
		subject, err := readSubject(filepath.Join(w.cfg.SubjectDir, tool.Name))
		if err != nil {
			return nil, fmt.Errorf("read the subject of the tool %q: %w", tool.Name, err)
		}
		if subject != "" {
			subjects[tool.Name] = subject
		}
	}
	if len(subjects) == 0 {
		return nil, nil
	}
	return json.Marshal(access.TokensRequest{Subjects: subjects})
}

// readSubject reads one subject, trimmed, and none where its file is absent. One over TOK-1's bound is
// refused.
func readSubject(name string) (string, error) {
	file, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, access.MaxSubjectBytes+1))
	if err != nil {
		return "", err
	}
	subject := strings.TrimSpace(string(raw))
	if len(subject) > access.MaxSubjectBytes {
		return "", fmt.Errorf("it holds more than %d bytes", access.MaxSubjectBytes)
	}
	return subject, nil
}

// tokenFiles are the files of one renewal of the workspace's tokens: a fresh adapter token, at least
// 128 random bits (AUTH-1), first, then the session's tokens where given, the model's only where model
// is set, each with its trust where space answers one, and how long they stand before they are written
// again (TOK-2, TRUST-2). A tool whose name gives no token file under TokenDir is refused.
func tokenFiles(tokens *access.SessionTokens, space access.Workspace, model bool) (string, []access.File, time.Duration, error) {
	adapter := rand.Text() + rand.Text()
	files := []access.File{{Path: agent.TokenPath, Content: []byte(adapter)}}
	if tokens == nil {
		return adapter, files, 0, nil
	}
	shortest := int64(math.MaxInt32)
	if model {
		if tokens.Model.Token == "" || tokens.Model.ExpiresIn <= 0 {
			return "", nil, 0, errors.New("the connector answered no model token")
		}
		files = append(files, access.File{Path: ModelTokenPath, Content: []byte(tokens.Model.Token)})
		if space.Model.Trust != "" {
			files = append(files, access.File{Path: ModelTrustPath, Content: []byte(space.Model.Trust)})
		}
		shortest = tokens.Model.ExpiresIn
	}
	trusts := make(map[string]string, len(space.Tools))
	for _, tool := range space.Tools {
		trusts[tool.Name] = tool.Trust
	}
	tools := make([]string, 0, len(tokens.Tools))
	for name := range tokens.Tools {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	for _, name := range tools {
		token := tokens.Tools[name]
		path := ToolTokenPath(name)
		if strings.Contains(name, "/") || access.CheckTokenPath(path) != nil || token.Token == "" || token.ExpiresIn <= 0 {
			return "", nil, 0, fmt.Errorf("the connector answered a token for a tool %q no token file is written for", name)
		}
		files = append(files, access.File{Path: path, Content: []byte(token.Token)})
		if trust := trusts[name]; trust != "" {
			files = append(files, access.File{Path: ToolTrustPath(name), Content: []byte(trust)})
		}
		shortest = min(shortest, token.ExpiresIn)
	}
	return adapter, files, renewal(shortest), nil
}

// renewal is how long tokens whose shortest lives seconds stand before they are written again: two
// thirds of that life, and 40 minutes at most (TOK-2).
func renewal(seconds int64) time.Duration {
	return min(renewEvery, time.Duration(seconds)*time.Second*2/3)
}

// write writes files, the adapter token first, in as few writes as FILE-1's bounds allow, and holds
// the adapter token once the write that carries it is answered. Files beyond the adapter's are the
// session's tokens.
func (w *Workspace) write(ctx context.Context, adapter string, files []access.File) error {
	w.mu.Lock()
	w.writing = adapter
	w.mu.Unlock()
	for _, batch := range writes(files) {
		body, err := json.Marshal(access.Files{Files: batch})
		if err != nil {
			return err
		}
		if _, _, err := w.call(ctx, http.MethodPut, access.FilesSuffix, body); err != nil {
			return err
		}
		w.mu.Lock()
		w.adapter, w.writing = adapter, ""
		w.mu.Unlock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(files) > 1 {
		w.status.TokensWrittenAt = w.cfg.Now()
	}
	return nil
}

// writes splits files, in order, into the bodies of FILE-1's writes: each holds at most MaxFiles
// files and MaxContentBytes of content.
func writes(files []access.File) [][]access.File {
	var all [][]access.File
	start, size := 0, 0
	for i, file := range files {
		if i > start && (i-start == access.MaxFiles || size+len(file.Content) > access.MaxContentBytes) {
			all = append(all, files[start:i])
			start, size = i, 0
		}
		size += len(file.Content)
	}
	return append(all, files[start:])
}

// Dial opens one connection to the adapter's port through the connector (DIAL-1). A workspace that is
// not running wakes Run to acquire it again. Dialling again after a broken connection is the caller's
// (DIAL-2).
func (w *Workspace) Dial(ctx context.Context) (net.Conn, error) {
	_, tlsConfig, err := w.clients()
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(w.base + access.DialSuffix)
	if err != nil {
		return nil, err
	}
	request, err := w.request(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", access.DialProtocol)
	address := target.Host
	if target.Port() == "" {
		address = net.JoinHostPort(target.Hostname(), "443")
	}
	dialer := &tls.Dialer{Config: tlsConfig}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("dial the connector: %w", err)
	}
	if err := request.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("dial the connector: %w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("dial the connector: %w", err)
	}
	if response.StatusCode == http.StatusSwitchingProtocols {
		w.answered()
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	defer func() { _ = conn.Close() }()
	body, _ := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	return nil, w.refused("dial", response, body)
}

// bufferedConn reads first what the 101's reader buffered past the answer.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// call makes one request of the workspace's suffix, and answers the body and headers of a 2xx answer,
// or the refusal.
func (w *Workspace) call(ctx context.Context, method, suffix string, body []byte) ([]byte, http.Header, error) {
	client, _, err := w.clients()
	if err != nil {
		return nil, nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := w.request(ctx, method, w.base+suffix, reader)
	if err != nil {
		return nil, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("ask the connector: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer))
	if err != nil {
		return nil, nil, fmt.Errorf("read the connector's answer: %w", err)
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		w.answered()
		return answer, response.Header, nil
	}
	return nil, nil, w.refused(callName(method, suffix), response, answer)
}

func callName(method, suffix string) string {
	switch {
	case suffix == access.FilesSuffix:
		return "files"
	case suffix == access.TokensSuffix:
		return "session tokens"
	case method == http.MethodPut:
		return "acquire"
	default:
		return "read"
	}
}

// request is a request of target carrying the place's credential, read again now, and a proof of it
// signed with the process's key (CRED-1, PROOF-1). It first waits as AUTH-2 says where the last
// request was answered 401.
func (w *Workspace) request(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	w.authMu.Lock()
	wait := w.authWait
	w.authMu.Unlock()
	if wait > 0 {
		if err := w.cfg.Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
	read, err := os.ReadFile(w.cfg.CredentialFile)
	if err != nil {
		// The path error names the file and the failure, never its content.
		return nil, fmt.Errorf("read the place credential: %w", err)
	}
	credential := string(bytes.TrimSpace(read))
	proof, err := w.proof(method, target, credential)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("ask the connector: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set(headerProof, proof)
	if w.cfg.Bot != "" {
		request.Header.Set(access.HeaderBot, w.cfg.Bot)
	}
	return request, nil
}

// proof is a DPoP proof of the request, bound to the credential (PROOF-1).
func (w *Workspace) proof(method, target, credential string) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: w.cfg.Key},
		(&jose.SignerOptions{EmbedJWK: true}).WithType("dpop+jwt"))
	if err != nil {
		return "", fmt.Errorf("sign the proof: %w", err)
	}
	ath := sha256.Sum256([]byte(credential))
	proof, err := jwt.Signed(signer).Claims(map[string]any{
		"htm": method, "htu": target, "iat": w.cfg.Now().Unix(), "jti": rand.Text(),
		"ath": base64.RawURLEncoding.EncodeToString(ath[:]),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("sign the proof: %w", err)
	}
	return proof, nil
}

// answered records an answer that is not 401, which ends AUTH-2's back-off.
func (w *Workspace) answered() {
	w.authMu.Lock()
	defer w.authMu.Unlock()
	w.authWait = 0
}

// refused reads a refusal (T-3), steps AUTH-2's back-off on a 401, and wakes Run to acquire again on
// not_running.
func (w *Workspace) refused(call string, response *http.Response, body []byte) error {
	refused := &refusal7{call: call, Status: response.StatusCode}
	var parsed access.ErrorBody
	if json.Unmarshal(body, &parsed) == nil {
		refused.Code = parsed.Error
	}
	if seconds, err := strconv.Atoi(response.Header.Get(access.HeaderRetryAfter)); err == nil && seconds > 0 {
		refused.retryAfter = time.Duration(seconds) * time.Second
	}
	w.authMu.Lock()
	if response.StatusCode == http.StatusUnauthorized {
		w.authWait = min(max(w.authWait*2, firstWait), lastWait)
	} else {
		w.authWait = 0
	}
	w.authMu.Unlock()
	w.mu.Lock()
	w.status.Refusal = string(refused.Code)
	w.mu.Unlock()
	if refused.Code == access.CodeNotRunning {
		select {
		case w.reacquire <- struct{}{}:
		default:
		}
	}
	return refused
}

// refusal7 is interface 7's refusal of one call. Its message names the call, the status and the code,
// and nothing of the request.
type refusal7 struct {
	call       string
	Status     int
	Code       access.Code
	retryAfter time.Duration
}

func (r *refusal7) Error() string {
	return fmt.Sprintf("the connector refused %s: %d %s", r.call, r.Status, r.Code)
}

// clients reads the connector's trust again, and answers the client and the dial's TLS configuration
// trusting it alone. Both offer HTTP/1.1 alone, which the dial's upgrade needs (DIAL-1).
func (w *Workspace) clients() (*http.Client, *tls.Config, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	changed, err := w.trust.read()
	if err != nil {
		return nil, nil, err
	}
	if changed || w.client == nil {
		w.tlsConfig = &tls.Config{RootCAs: w.trust.roots, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}}
		w.client = &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: w.tlsConfig.Clone()},
			// A redirect would carry the credential wherever it pointed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return w.client, w.tlsConfig, nil
}
