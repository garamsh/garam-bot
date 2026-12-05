package bot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

const (
	// hostingTimeout bounds a call that is not held, and the margin of one that is.
	hostingTimeout = 30 * time.Second
	// maxAssignment bounds an assignment's answer, which holds every Bot of the host.
	maxAssignment = 16 << 20
)

// hostingClient is interface 9's client: it presents the host's credential, read again for each
// request (CRED-1), with a proof under the host's own key (KEY-1), to a server verified against the
// trust file alone (T-1). A 401 and a Retry-After hold back every later request of the host (AUTH-2,
// REN-1).
type hostingClient struct {
	base           string
	credentialFile string
	key            *ecdsa.PrivateKey
	now            func() time.Time
	sleep          func(ctx context.Context, d time.Duration) error

	mu       sync.Mutex
	trust    placeTrust
	client   *http.Client
	authWait time.Duration
	until    time.Time
}

// hostingRefusal is an answer that is not a success (T-3). Its message names the status and the code,
// and nothing of the request.
type hostingRefusal struct {
	status int
	code   hosting.Code
}

func (r *hostingRefusal) Error() string {
	return fmt.Sprintf("the hosting server answered %d %s", r.status, r.code)
}

// repeatable is whether a call that failed with err is made again: one not answered, or answered 401,
// 429 or a 5xx (TASK-3).
func repeatable(err error) bool {
	var refused *hostingRefusal
	if !errors.As(err, &refused) {
		return err != nil
	}
	return refused.status == http.StatusUnauthorized || refused.status == http.StatusTooManyRequests || refused.status >= 500
}

// assignment reads the host's assignment, held by the server while after is its current cursor
// (ASSIGN-2).
func (c *hostingClient) assignment(ctx context.Context, after string) (hosting.Assignment, error) {
	query := url.Values{hosting.QueryWait: {strconv.Itoa(int(hosting.MaxWait.Seconds()))}}
	if after != "" {
		query.Set(hosting.QueryAfter, after)
	}
	var assignment hosting.Assignment
	answer, err := c.call(ctx, http.MethodGet, hosting.AssignmentPath, query, nil, hosting.MaxWait+hostingTimeout)
	if err != nil {
		return assignment, err
	}
	if err := json.Unmarshal(answer, &assignment); err != nil || assignment.Cursor == "" || assignment.Namespace == "" {
		return assignment, errors.New("the hosting server answered no assignment")
	}
	return assignment, nil
}

// put sends body to path.
func (c *hostingClient) put(ctx context.Context, path string, body any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, http.MethodPut, path, nil, encoded, hostingTimeout)
	return err
}

func (c *hostingClient) call(ctx context.Context, method, path string, query url.Values, body []byte, timeout time.Duration) ([]byte, error) {
	if err := c.hold(ctx); err != nil {
		return nil, err
	}
	client, err := c.trusting()
	if err != nil {
		return nil, err
	}
	read, err := os.ReadFile(c.credentialFile)
	if err != nil {
		// The path error names the file and the failure, never its content.
		return nil, fmt.Errorf("read the host's credential: %w", err)
	}
	credential := string(bytes.TrimSpace(read))
	target := c.base + path
	digest := sha256.Sum256([]byte(credential))
	proof, err := signProof(c.key, c.now, map[string]any{
		"htm": method, "htu": target, "ath": base64.RawURLEncoding.EncodeToString(digest[:]),
	})
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("ask the hosting server: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set(hosting.HeaderProof, proof)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("ask the hosting server: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAssignment))
	if err != nil {
		return nil, fmt.Errorf("read the hosting server's answer: %w", err)
	}
	c.heed(response)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return answer, nil
	}
	var parsed hosting.ErrorBody
	_ = json.Unmarshal(answer, &parsed)
	return nil, &hostingRefusal{status: response.StatusCode, code: parsed.Error}
}

// hold waits out what earlier answers asked: AUTH-2's back-off, or the rest of a Retry-After.
func (c *hostingClient) hold(ctx context.Context) error {
	c.mu.Lock()
	wait := c.authWait
	if !c.until.IsZero() {
		wait = max(wait, c.until.Sub(c.now()))
	}
	c.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	return c.sleep(ctx, wait)
}

// heed records what response asks of the requests after it.
func (c *hostingClient) heed(response *http.Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if response.StatusCode == http.StatusUnauthorized {
		c.authWait = min(max(c.authWait*2, firstWait), lastWait)
		return
	}
	c.authWait = 0
	if response.StatusCode != http.StatusTooManyRequests && response.StatusCode != http.StatusServiceUnavailable {
		return
	}
	if seconds, err := strconv.Atoi(response.Header.Get(hosting.HeaderRetryAfter)); err == nil && seconds > 0 {
		c.until = c.now().Add(min(time.Duration(seconds)*time.Second, lastWait))
	}
}

// trusting reads the trust file again, and answers a client trusting its certificates alone (T-1).
func (c *hostingClient) trusting() (*http.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed, err := c.trust.read()
	if err != nil {
		return nil, err
	}
	if changed {
		if c.client != nil {
			c.client.CloseIdleConnections()
		}
		c.client = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: c.trust.roots, MinVersion: tls.VersionTLS13},
			},
			// A redirect would carry the credential wherever it pointed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return c.client, nil
}

func newHostingClient(o Options) (*hostingClient, error) {
	if o.HostingTrustFile == "" || o.HostingCredentialFile == "" {
		return nil, errNoHostingFiles
	}
	base, err := url.Parse(o.HostingURL)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.RawQuery != "" {
		return nil, fmt.Errorf("--hosting-url %q: want an https URL", o.HostingURL)
	}
	key, err := NewKey()
	if err != nil {
		return nil, err
	}
	wait := o.Sleep
	if wait == nil {
		wait = sleep
	}
	return &hostingClient{
		base: strings.TrimRight(o.HostingURL, "/"), credentialFile: o.HostingCredentialFile, key: key,
		now: o.Now, sleep: wait, trust: placeTrust{file: o.HostingTrustFile},
	}, nil
}
