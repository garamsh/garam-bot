// Package gatewayissuer is the workspace access domain's ModelIssuer over interface 5's issue surface:
// it obtains a Bot's model token from its place's model gateway with the connector's own credential.
package gatewayissuer

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
)

const (
	// defaultTimeout bounds one call of the issue surface.
	defaultTimeout = 10 * time.Second
	// rootsFresh is how long the gateway's roots are used before they are read again. The gateway
	// publishes a new root an hour and ten minutes before it serves it, so the connector answers it
	// with most of that hour left.
	rootsFresh = 30 * time.Second
	// rootsStale is how long the roots last read are answered while they cannot be read again: well
	// within the hour and ten minutes the gateway publishes a new root before it serves it.
	rootsStale = 5 * time.Minute
	// maxRetry bounds the wait a gateway's Retry-After is answered with.
	maxRetry = time.Hour
	// maxAnswer bounds the issue surface's answer read, which is one ModelToken.
	maxAnswer = 16 << 10
)

// Roots reads the roots a place's gateway publishes, PEM, and "" while it has published none.
type Roots interface {
	Roots(ctx context.Context) (string, error)
}

// Config is what an Issuer is built from.
type Config struct {
	// BaseURL is the base URL the place gives its issuer, below which its gateway's issue surface is
	// (T-2): the model surface's base URL, or one apart from it.
	BaseURL string
	// CredentialFile holds the connector's projected ServiceAccount token of the audience
	// garam-model-gateway, read again for each call, as the kubelet replaces it (ISS-1).
	CredentialFile string
	// Roots, where set, are the roots the gateway's certificate is verified against, alone, and are
	// answered as the model's trust (TRUST-1). Nil, the system's roots verify it and no trust is answered.
	Roots Roots
	// Timeout bounds one call, 10 seconds by default. Now is the clock. Log takes the warning that the
	// roots are answered stale.
	Timeout time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Issuer is a place's ModelIssuer.
type Issuer struct {
	cfg    Config
	tokens string

	mu      sync.Mutex
	roots   string
	readAt  time.Time
	triedAt time.Time
	failed  error
	client  *http.Client
	trusted string
}

var _ workspaceaccess.ModelIssuer = (*Issuer)(nil)

// New returns the Issuer under cfg, refusing a base URL that is no https URL without credentials, as
// the gateway serves HTTPS alone (T-1).
func New(cfg Config) (*Issuer, error) {
	base, err := url.Parse(cfg.BaseURL)
	switch {
	case err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "":
		return nil, fmt.Errorf("the model gateway's URL %q is no https URL without credentials or a query", cfg.BaseURL)
	case cfg.CredentialFile == "":
		return nil, errors.New("the issuer needs the file of its credential")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Issuer{cfg: cfg, tokens: strings.TrimRight(cfg.BaseURL, "/") + gateway.TokensPath}, nil
}

// Available answers false while the gateway has published no roots, and true otherwise: a failed read
// is the token call's to answer.
func (i *Issuer) Available(ctx context.Context) bool {
	if i.cfg.Roots == nil {
		return true
	}
	roots, err := i.readRoots(ctx)
	return err != nil || roots != ""
}

func (i *Issuer) Trust(ctx context.Context) (string, error) {
	if i.cfg.Roots == nil {
		return "", nil
	}
	return i.readRoots(ctx)
}

// ModelToken asks the gateway for bot's model token (ISS-2), with the connector's credential, verifying
// the gateway against its roots and following no redirect, so the credential reaches the gateway alone.
func (i *Issuer) ModelToken(ctx context.Context, bot workspaceaccess.Bot, uid string) (access.Token, error) {
	client, err := i.clientNow(ctx)
	if err != nil {
		return access.Token{}, err
	}
	credential, err := os.ReadFile(i.cfg.CredentialFile)
	if err != nil {
		return access.Token{}, fmt.Errorf("read the issuer's credential: %w", err)
	}
	body, err := json.Marshal(gateway.TokenRequest{Namespace: bot.Namespace, Name: bot.Name, UID: uid})
	if err != nil {
		return access.Token{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, i.cfg.Timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, i.tokens, bytes.NewReader(body))
	if err != nil {
		return access.Token{}, err
	}
	request.Header.Set(gateway.HeaderAuthorization, "Bearer "+strings.TrimSpace(string(credential)))
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return access.Token{}, fmt.Errorf("call the model gateway's issue surface: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	if err != nil || len(answer) > maxAnswer {
		return access.Token{}, errors.New("the model gateway's answer could not be read")
	}
	if response.StatusCode != http.StatusOK {
		// The refusal's code alone: its description is the gateway's text, which a log need not carry.
		var refusal gateway.ErrorBody
		_ = json.Unmarshal(answer, &refusal)
		err := fmt.Errorf("the model gateway answered %d %q", response.StatusCode, refusal.Error)
		if wait, ok := retryAfter(response); ok {
			return access.Token{}, workspaceaccess.RetryError{Err: err, Wait: wait}
		}
		return access.Token{}, err
	}
	var issued gateway.ModelToken
	if err := json.Unmarshal(answer, &issued); err != nil {
		return access.Token{}, errors.New("the model gateway answered no ModelToken")
	}
	if issued.Token == "" || issued.ExpiresIn <= 0 || issued.ExpiresIn > int64(gateway.MaxTokenLife/time.Second) {
		return access.Token{}, errors.New("the model gateway answered no token, or one living past an hour")
	}
	return access.Token{Token: issued.Token, ExpiresIn: issued.ExpiresIn}, nil
}

// readRoots answers the gateway's roots, read again once rootsFresh has passed. Where that read fails,
// the roots last read are answered for rootsStale after it, and the read is not tried again within
// rootsFresh, so a passing failure of the API server refuses no call.
func (i *Issuer) readRoots(ctx context.Context) (string, error) {
	now := i.cfg.Now()
	i.mu.Lock()
	roots, readAt, triedAt, failed := i.roots, i.readAt, i.triedAt, i.failed
	i.mu.Unlock()
	if triedAt.IsZero() || now.Sub(triedAt) >= rootsFresh {
		read, err := i.cfg.Roots.Roots(ctx)
		i.mu.Lock()
		i.triedAt, i.failed = now, err
		if err == nil {
			i.roots, i.readAt = read, now
		}
		i.mu.Unlock()
		if err == nil {
			return read, nil
		}
		failed = err
		i.cfg.Log.Warn("the model gateway's roots could not be read", "error", err)
	}
	switch {
	case failed == nil:
		return roots, nil
	case !readAt.IsZero() && now.Sub(readAt) < rootsStale:
		return roots, nil
	default:
		return "", fmt.Errorf("read the model gateway's roots: %w", failed)
	}
}

// retryAfter answers the wait a refusal's Retry-After names in seconds, bounded by maxRetry.
func retryAfter(response *http.Response) (time.Duration, bool) {
	seconds, err := strconv.Atoi(response.Header.Get(gateway.HeaderRetryAfter))
	if err != nil || seconds < 0 {
		return 0, false
	}
	return min(time.Duration(seconds)*time.Second, maxRetry), true
}

// clientNow answers the client a call is made with: one verifying the gateway against its roots as
// read now, where the Issuer has them, made again when they change.
func (i *Issuer) clientNow(ctx context.Context) (*http.Client, error) {
	var roots *x509.CertPool
	trusted := ""
	if i.cfg.Roots != nil {
		read, err := i.readRoots(ctx)
		if err != nil {
			return nil, err
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(read)) {
			return nil, errors.New("the model gateway has published no root")
		}
		trusted = read
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.client != nil && i.trusted == trusted {
		return i.client, nil
	}
	if i.client != nil {
		i.client.CloseIdleConnections()
	}
	i.client = &http.Client{
		Transport: &http.Transport{
			// The environment's proxy, which reaches garam, is not the way to the place's gateway.
			Proxy:           nil,
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			IdleConnTimeout: 90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	i.trusted = trusted
	return i.client, nil
}
