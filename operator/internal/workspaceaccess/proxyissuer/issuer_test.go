package proxyissuer_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/proxyissuer"
)

const (
	uid = "bot-uid"
	// secretCredential is the connector's credential, looked for where it must not be.
	secretCredential = "credential-of-the-connector"
	subject          = "the-bots-own-token-for-deploy"
	githubTool       = "github"
	deployTool       = "deploy"
	deployAud        = "deploy.example.com"
	// tokenFile and proxyURL are a credential's file and a proxy's URL that New is given, and no call reads.
	tokenFile = "/run/token"
	proxyURL  = "https://tools.invalid:8444"
)

var mira = workspaceaccess.Bot{Namespace: "game-team", Name: "mira"}

// catalogs answers the one catalog it holds, whatever UID it is asked for, as a ConfigMap of the UID's
// name may hold another's, or err.
type catalogs struct {
	catalog toolcatalog.Catalog
	held    bool
	err     error
}

func (c catalogs) Catalog(context.Context, string) (toolcatalog.Catalog, bool, error) {
	if c.err != nil {
		return toolcatalog.Catalog{}, false, c.err
	}
	return c.catalog, c.held, nil
}

// roots answers pem.
type roots struct{ pem string }

func (r roots) Roots(context.Context) (string, error) { return r.pem, nil }

// proxy is a tool proxy's issue surface over TLS that records each request and answers it with answer.
type proxy struct {
	server *httptest.Server
	root   string

	mu       sync.Mutex
	requests []interface8.TokenRequest
	auth     []string
	answer   func(w http.ResponseWriter, r interface8.TokenRequest)
}

func newProxy(t *testing.T) *proxy {
	t.Helper()
	p := &proxy{answer: func(w http.ResponseWriter, r interface8.TokenRequest) {
		_ = json.NewEncoder(w).Encode(interface8.ToolToken{Token: "tool-token-" + r.Tool, ExpiresIn: 3600})
	}}
	p.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request interface8.TokenRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		p.mu.Lock()
		if r.URL.Path == interface8.TokensPath {
			p.requests = append(p.requests, request)
			p.auth = append(p.auth, r.Header.Get(interface8.HeaderAuthorization))
		}
		answer := p.answer
		p.mu.Unlock()
		answer(w, request)
	}))
	t.Cleanup(p.server.Close)
	p.root = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.server.Certificate().Raw}))
	return p
}

// credentialFile is a file holding the connector's credential, as the kubelet projects it.
func credentialFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(secretCredential+"\n"), 0o600))
	return file
}

var catalog = toolcatalog.Catalog{Namespace: mira.Namespace, Name: mira.Name, UID: uid, Tools: []toolcatalog.Tool{
	{Name: githubTool, Mode: toolcatalog.ModeSecretRef},
	{Name: deployTool, Mode: toolcatalog.ModeFederated, Audience: deployAud},
}}

func newIssuer(t *testing.T, p *proxy, file string, c proxyissuer.Catalogs) *proxyissuer.Issuer {
	t.Helper()
	issuer, err := proxyissuer.New(proxyissuer.Config{
		BaseURL: p.server.URL, CredentialFile: file, Roots: roots{p.root}, Catalogs: c,
	})
	require.NoError(t, err)
	return issuer
}

func TestIssuer_AnswersTheToolsOfTheBotsOwnCatalogAlone(t *testing.T) {
	p := newProxy(t)
	tools, err := newIssuer(t, p, tokenFile, catalogs{catalog: catalog, held: true}).Tools(context.Background(), mira, uid)
	require.NoError(t, err)
	assert.Equal(t, []workspaceaccess.PlaceTool{{Name: githubTool}, {Name: deployTool, Audience: deployAud}}, tools)

	other, otherUID, otherNamespace := catalog, catalog, catalog
	other.Name, otherUID.UID, otherNamespace.Namespace = "another", "other", "another-team"
	for name, c := range map[string]catalogs{
		"a catalog of another Bot":                   {catalog: other, held: true},
		"a catalog of the name, another":             {catalog: otherUID, held: true},
		"a catalog of the name in another namespace": {catalog: otherNamespace, held: true},
	} {
		tools, err := newIssuer(t, p, tokenFile, c).Tools(context.Background(), mira, uid)
		require.NoError(t, err, name)
		assert.Empty(t, tools, name)
	}
	_, err = newIssuer(t, p, tokenFile, catalogs{err: errors.New("the API server is unreachable")}).
		Tools(context.Background(), mira, uid)
	assert.Error(t, err, "an unread catalog is no catalog of no tool")
	assert.NotErrorIs(t, err, workspaceaccess.ErrToolsNotKnown, "an unread catalog is not known absent")
}

func TestIssuer_AnswersABotOfNoCatalogYetNotKnownForAWhile(t *testing.T) {
	tools, err := newIssuer(t, newProxy(t), tokenFile, catalogs{catalog: catalog}).Tools(context.Background(), mira, uid)
	assert.Empty(t, tools)
	require.ErrorIs(t, err, workspaceaccess.ErrToolsNotKnown, "the manager has not written the Bot's catalog yet")
	var retry workspaceaccess.RetryError
	require.ErrorAs(t, err, &retry)
	assert.Positive(t, retry.Wait)
}

func TestIssuer_AnswersAToolTheProxyDoesNotHoldYetForAWhile(t *testing.T) {
	p := newProxy(t)
	p.answer = func(w http.ResponseWriter, _ interface8.TokenRequest) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(interface8.ErrorBody{Error: interface8.CodeUnknownTool})
	}
	_, err := newIssuer(t, p, credentialFile(t), catalogs{}).
		ToolTokens(context.Background(), mira, uid, []workspaceaccess.PlaceTool{{Name: githubTool}}, nil)
	var retry workspaceaccess.RetryError
	require.ErrorAs(t, err, &retry, "the catalog and the proxy's Secret disagree for a moment: %v", err)
	assert.Positive(t, retry.Wait)

	p.answer = func(w http.ResponseWriter, _ interface8.TokenRequest) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(interface8.ErrorBody{Error: interface8.CodeForbidden})
	}
	_, err = newIssuer(t, p, credentialFile(t), catalogs{}).
		ToolTokens(context.Background(), mira, uid, []workspaceaccess.PlaceTool{{Name: githubTool}}, nil)
	require.Error(t, err)
	assert.False(t, errors.As(err, &retry), "control: another refusal without Retry-After is not to wait for")
}

func TestIssuer_ObtainsEachToolsTokenWithItsCredentialAndAFederatedToolsSubjectAlone(t *testing.T) {
	p := newProxy(t)
	issuer := newIssuer(t, p, credentialFile(t), catalogs{catalog: catalog, held: true})
	tools, err := issuer.Tools(context.Background(), mira, uid)
	require.NoError(t, err)
	tokens, err := issuer.ToolTokens(context.Background(), mira, uid, tools,
		map[string]string{deployTool: subject, githubTool: "not-sent"})
	require.NoError(t, err)
	assert.Equal(t, map[string]access.Token{
		githubTool: {Token: "tool-token-github", ExpiresIn: 3600}, deployTool: {Token: "tool-token-deploy", ExpiresIn: 3600},
	}, tokens)
	p.mu.Lock()
	defer p.mu.Unlock()
	assert.Equal(t, []interface8.TokenRequest{
		{Namespace: mira.Namespace, Name: mira.Name, UID: uid, Tool: githubTool},
		{Namespace: mira.Namespace, Name: mira.Name, UID: uid, Tool: deployTool, Subject: subject},
	}, p.requests, "the subject goes with the federated tool alone")
	assert.Equal(t, []string{"Bearer " + secretCredential, "Bearer " + secretCredential}, p.auth)
	trust, err := issuer.ToolTrust(context.Background())
	require.NoError(t, err)
	assert.Equal(t, p.root, trust, "the proxy's roots are each tool's trust")
}

func TestIssuer_VerifiesTheProxyAgainstItsRootsAlone(t *testing.T) {
	p := newProxy(t)
	other, err := certificate.Issue("tool-proxy", []string{"127.0.0.1"}, time.Now(), time.Hour)
	require.NoError(t, err)
	issuer, err := proxyissuer.New(proxyissuer.Config{
		BaseURL: p.server.URL, CredentialFile: credentialFile(t),
		Roots:    roots{string(certificate.Bundle(other))},
		Catalogs: catalogs{},
	})
	require.NoError(t, err)
	_, err = issuer.ToolTokens(context.Background(), mira, uid, []workspaceaccess.PlaceTool{{Name: githubTool}}, nil)
	assert.Error(t, err, "a proxy whose certificate the roots do not verify")
	p.mu.Lock()
	assert.Empty(t, p.requests, "no request reaches it")
	p.mu.Unlock()
}

func TestIssuer_FollowsNoRedirectWithItsCredential(t *testing.T) {
	p, elsewhere := newProxy(t), newProxy(t)
	p.answer = func(w http.ResponseWriter, _ interface8.TokenRequest) {
		w.Header().Set("Location", elsewhere.server.URL+interface8.TokensPath)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	issuer := newIssuer(t, p, credentialFile(t), catalogs{})
	_, err := issuer.ToolTokens(context.Background(), mira, uid, []workspaceaccess.PlaceTool{{Name: githubTool}}, nil)
	assert.Error(t, err)
	elsewhere.mu.Lock()
	assert.Empty(t, elsewhere.auth, "the credential reaches the proxy alone")
	elsewhere.mu.Unlock()
}

func TestIssuer_CarriesTheProxysRetryAfterAndNeitherItsCredentialNorTheProxysDescription(t *testing.T) {
	p := newProxy(t)
	p.answer = func(w http.ResponseWriter, _ interface8.TokenRequest) {
		w.Header().Set(interface8.HeaderRetryAfter, "7")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(interface8.ErrorBody{
			Error: interface8.CodeTemporarilyUnavailable, Description: "the place at 10.0.0.1 is down",
		})
	}
	issuer := newIssuer(t, p, credentialFile(t), catalogs{})
	_, err := issuer.ToolTokens(context.Background(), mira, uid,
		[]workspaceaccess.PlaceTool{{Name: deployTool, Audience: deployAud}}, map[string]string{deployTool: subject})
	var retry workspaceaccess.RetryError
	require.ErrorAs(t, err, &retry)
	assert.Equal(t, "7s", retry.Wait.String())
	for _, secret := range []string{secretCredential, "10.0.0.1", subject} {
		assert.NotContains(t, err.Error(), secret)
	}
}

func TestIssuer_RefusesAnAnswerOfNoTokenOrOneLivingPastAnHour(t *testing.T) {
	for name, token := range map[string]interface8.ToolToken{
		"no token":           {ExpiresIn: 3600},
		"past an hour":       {Token: "t", ExpiresIn: 3601},
		"of no life":         {Token: "t"},
		"control: one token": {Token: "t", ExpiresIn: 3600},
	} {
		p := newProxy(t)
		p.answer = func(w http.ResponseWriter, _ interface8.TokenRequest) { _ = json.NewEncoder(w).Encode(token) }
		_, err := newIssuer(t, p, credentialFile(t), catalogs{}).
			ToolTokens(context.Background(), mira, uid, []workspaceaccess.PlaceTool{{Name: githubTool}}, nil)
		if name == "control: one token" {
			assert.NoError(t, err, name)
			continue
		}
		assert.Error(t, err, name)
	}
}

func TestNew_RefusesAProxyNotServedOverHTTPSOrAnIssuerWithoutItsCredentialOrCatalogs(t *testing.T) {
	for name, cfg := range map[string]proxyissuer.Config{
		"http":                   {BaseURL: "http://tools.invalid:8444", CredentialFile: tokenFile, Catalogs: catalogs{}},
		"credentials in the URL": {BaseURL: "https://u:p@tools.invalid", CredentialFile: tokenFile, Catalogs: catalogs{}},
		"no credential file":     {BaseURL: proxyURL, Catalogs: catalogs{}},
		"no catalogs":            {BaseURL: proxyURL, CredentialFile: tokenFile},
	} {
		_, err := proxyissuer.New(cfg)
		assert.Error(t, err, name)
	}
	_, err := proxyissuer.New(proxyissuer.Config{BaseURL: proxyURL, CredentialFile: tokenFile, Catalogs: catalogs{}})
	assert.NoError(t, err, "control")
}
