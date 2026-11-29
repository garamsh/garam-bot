// Package proxyissuer is the workspace access domain's ToolIssuer over interface 8's issue surface: it
// reads the tools a Bot's place holds available from the Bot's tool catalog, and obtains each tool's
// token from the place's tool proxy with the connector's own credential (operator ADR 0103).
package proxyissuer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/issuertrust"
)

const (
	// defaultTimeout bounds one call of the issue surface.
	defaultTimeout = 10 * time.Second
	// maxAnswer bounds the issue surface's answer read, which is one ToolToken.
	maxAnswer = 16 << 10
	// notKnownWait is how long a Bot's call waits for a catalog the manager has not written yet.
	notKnownWait = 5 * time.Second
	// unknownToolWait is how long a call waits where the proxy holds no tool the catalog names. The
	// manager writes a tool into the Bot's Secret before the catalog names it, and drops it from the
	// catalog before the Secret (operator ADR 0103), so the two disagree only where a write fell between
	// the catalog's read and the proxy's, and the next call's reads agree.
	unknownToolWait = time.Second
)

// Catalogs reads the tool catalog of the Bot of uid, and whether there is one.
type Catalogs interface {
	Catalog(ctx context.Context, uid string) (toolcatalog.Catalog, bool, error)
}

// Config is what an Issuer is built from.
type Config struct {
	// BaseURL is the base URL of the tool proxy's issue surface, apart from its tool surface (T-2).
	BaseURL string
	// CredentialFile holds the connector's projected ServiceAccount token of the audience
	// garam-tool-proxy, read again for each call, as the kubelet replaces it (ISS-1).
	CredentialFile string
	// Roots are the roots the proxy's certificate is verified against, alone, and are answered as each
	// tool's trust (TRUST-1). Nil, the system's roots verify it and no trust is answered.
	Roots issuertrust.Roots
	// Catalogs are the Bots' tool catalogs, which name the tools the place holds available.
	Catalogs Catalogs
	// Timeout bounds one call, 10 seconds by default. Now is the clock. Log takes the warning that the
	// roots are answered stale.
	Timeout time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Issuer is a place's ToolIssuer.
type Issuer struct {
	cfg    Config
	tokens string
	trust  *issuertrust.Trust
}

var _ workspaceaccess.ToolIssuer = (*Issuer)(nil)

// New returns the Issuer under cfg, refusing a base URL that is no https URL without credentials, as
// the proxy serves HTTPS alone (T-1).
func New(cfg Config) (*Issuer, error) {
	base, err := url.Parse(cfg.BaseURL)
	switch {
	case err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "":
		return nil, fmt.Errorf("the tool proxy's URL %q is no https URL without credentials or a query", cfg.BaseURL)
	case cfg.CredentialFile == "" || cfg.Catalogs == nil:
		return nil, errors.New("the issuer needs the file of its credential and the Bots' tool catalogs")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	trust := issuertrust.New(issuertrust.Config{Service: "tool proxy", Roots: cfg.Roots, Now: cfg.Now, Log: cfg.Log})
	return &Issuer{cfg: cfg, tokens: strings.TrimRight(cfg.BaseURL, "/") + interface8.TokensPath, trust: trust}, nil
}

// Tools answers the tools the Bot's catalog names. Where it has no catalog, the place holds no view of
// its tools yet, and the answer is ErrToolsNotKnown, to wait for. A catalog of another Bot under the
// UID's name names no tool of this one.
func (i *Issuer) Tools(ctx context.Context, bot workspaceaccess.Bot, uid string) ([]workspaceaccess.PlaceTool, error) {
	catalog, ok, err := i.cfg.Catalogs.Catalog(ctx, uid)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, workspaceaccess.RetryError{Err: workspaceaccess.ErrToolsNotKnown, Wait: notKnownWait}
	case catalog.Namespace != bot.Namespace || catalog.Name != bot.Name || catalog.UID != uid:
		return nil, nil
	}
	tools := make([]workspaceaccess.PlaceTool, 0, len(catalog.Tools))
	for _, tool := range catalog.Tools {
		tools = append(tools, workspaceaccess.PlaceTool{Name: tool.Name, Audience: tool.Audience})
	}
	return tools, nil
}

func (i *Issuer) ToolTrust(ctx context.Context) (string, error) { return i.trust.Roots(ctx) }

// ToolTokens asks the proxy for each of tools' token (ISS-2), with the connector's credential and, for
// a federated tool, its subject, verifying the proxy against its roots and following no redirect, so
// neither reaches anything but the proxy.
func (i *Issuer) ToolTokens(
	ctx context.Context, bot workspaceaccess.Bot, uid string, tools []workspaceaccess.PlaceTool,
	subjects map[string]string,
) (map[string]access.Token, error) {
	client, err := i.trust.Client(ctx)
	if err != nil {
		return nil, err
	}
	answer := make(map[string]access.Token, len(tools))
	for _, tool := range tools {
		request := interface8.TokenRequest{Namespace: bot.Namespace, Name: bot.Name, UID: uid, Tool: tool.Name}
		if tool.Audience != "" {
			request.Subject = subjects[tool.Name]
		}
		token, err := i.toolToken(ctx, client, request)
		if err != nil {
			return nil, fmt.Errorf("the tool %q: %w", tool.Name, err)
		}
		answer[tool.Name] = token
	}
	return answer, nil
}

func (i *Issuer) toolToken(ctx context.Context, client *http.Client, r interface8.TokenRequest) (access.Token, error) {
	credential, err := os.ReadFile(i.cfg.CredentialFile)
	if err != nil {
		return access.Token{}, fmt.Errorf("read the issuer's credential: %w", err)
	}
	body, err := json.Marshal(r)
	if err != nil {
		return access.Token{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, i.cfg.Timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, i.tokens, bytes.NewReader(body))
	if err != nil {
		return access.Token{}, err
	}
	request.Header.Set(interface8.HeaderAuthorization, "Bearer "+strings.TrimSpace(string(credential)))
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return access.Token{}, fmt.Errorf("call the tool proxy's issue surface: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	if err != nil || len(read) > maxAnswer {
		return access.Token{}, errors.New("the tool proxy's answer could not be read")
	}
	if response.StatusCode != http.StatusOK {
		// The refusal's code alone: its description is the proxy's text, which a log need not carry.
		var refusal interface8.ErrorBody
		_ = json.Unmarshal(read, &refusal)
		err := fmt.Errorf("the tool proxy answered %d %q", response.StatusCode, refusal.Error)
		if wait, ok := issuertrust.RetryAfter(response, interface8.HeaderRetryAfter); ok {
			return access.Token{}, workspaceaccess.RetryError{Err: err, Wait: wait}
		}
		if refusal.Error == interface8.CodeUnknownTool {
			// The catalog named a tool the proxy does not hold yet, or no longer: a moment's disagreement
			// of their reads, not a refusal of the Bot.
			return access.Token{}, workspaceaccess.RetryError{Err: err, Wait: unknownToolWait}
		}
		return access.Token{}, err
	}
	var issued interface8.ToolToken
	if err := json.Unmarshal(read, &issued); err != nil {
		return access.Token{}, errors.New("the tool proxy answered no ToolToken")
	}
	if issued.Token == "" || issued.ExpiresIn <= 0 || issued.ExpiresIn > int64(interface8.MaxTokenLife/time.Second) {
		return access.Token{}, errors.New("the tool proxy answered no token, or one living past an hour")
	}
	return access.Token{Token: issued.Token, ExpiresIn: issued.ExpiresIn}, nil
}
