package workspaceaccess_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
)

// The tools of the tests' catalog.
const (
	githubTool   = "github"
	deployTool   = "deploy"
	deployAud    = "deploy.example.com"
	gatewayAud   = "garam-model-gateway"
	toolsBaseURL = "https://tools.invalid/tool-proxy/v1alpha1/tools/"
)

// federated is a place whose catalog holds github, a secretRef tool, and deploy, a federated one, that
// the Bot declares, beside tools it holds unavailable or the Bot does not declare.
func federated(t *testing.T) (*harness, *process) {
	t.Helper()
	h := newHarness(t, options{placeAudiences: []string{gatewayAud}})
	h.issuer.catalog = []workspaceaccess.PlaceTool{
		{Name: githubTool},
		{Name: deployTool, Audience: deployAud},
		{Name: "undeclared"},
		{Name: "gateway", Audience: gatewayAud},
		{Name: "api-server", Audience: issuerURL},
		{Name: "workspace", Audience: workspaceaccess.DefaultAudience},
	}
	declared := h.bot()
	declared.Tools = []string{githubTool, deployTool, "gateway", "api-server", "workspace", "not-at-the-place"}
	h.namespaces.mu.Lock()
	h.namespaces.bots[workspaceaccess.Bot{Namespace: watched, Name: mira}] = declared
	h.namespaces.mu.Unlock()
	p := h.instance(declared)
	p.running()
	return h, p
}

// subject is the process's own token for audience, as its Pod's projected token is, its claims changed
// by change.
func (p *process) subject(audience string, change ...claimChange) string {
	p.h.t.Helper()
	return p.h.credential(watched, p.podName, p.pod.UID, append([]claimChange{func(claims *jwt.Claims, _ map[string]any) {
		claims.Audience = jwt.Audience{audience}
	}}, change...)...)
}

func (p *process) tokensWith(subjects map[string]string) answered {
	return p.call(http.MethodPost, mainPath+access.TokensSuffix, access.TokensRequest{Subjects: subjects})
}

func workspaceOf(t *testing.T, a answered) access.Workspace {
	t.Helper()
	require.Equal(t, http.StatusOK, a.status, a.raw)
	var space access.Workspace
	require.NoError(t, json.Unmarshal([]byte(a.raw), &space))
	return space
}

func TestWorkspace_AnswersTheToolsThePlaceHoldsAvailableAtTheProxysPathWithItsTrustAndAudience(t *testing.T) {
	h, p := federated(t)
	root, err := certificate.Issue("tool-proxy", []string{"tools.invalid"}, time.Now(), time.Hour)
	require.NoError(t, err)
	trust := string(certificate.Bundle(root))
	h.issuer.mu.Lock()
	h.issuer.toolTrust = trust
	h.issuer.mu.Unlock()

	tools := workspaceOf(t, p.call(http.MethodGet, mainPath, nil)).Tools
	assert.Equal(t, []access.Tool{
		{Name: deployTool, URL: toolsBaseURL + deployTool, Trust: trust, Federated: &access.Federated{Audience: deployAud}},
		{Name: githubTool, URL: toolsBaseURL + githubTool, Trust: trust},
	}, tools, "the tools the place holds available and the Bot declares, less those of the place's own audiences")

	h.issuer.mu.Lock()
	h.issuer.toolTrust = "not a root"
	h.issuer.mu.Unlock()
	refused := p.call(http.MethodGet, mainPath, nil)
	assert.Equal(t, http.StatusServiceUnavailable, refused.status, "a tool trust TRUST-1 does not take")
	assert.NotContains(t, refused.raw, "not a root")
}

func TestWorkspace_AnswersEachDeclaredToolWhereThePlaceHasNoToolIssuer(t *testing.T) {
	h := newHarness(t, options{noToolIssuer: true})
	p := h.instance(h.bot())
	tools := workspaceOf(t, p.acquire()).Tools
	assert.Equal(t, []access.Tool{{Name: githubTool, URL: toolsBaseURL + githubTool}}, tools)
}

func TestTokens_PassesTheCallersOwnSubjectForEachFederatedToolToTheIssuer(t *testing.T) {
	h, p := federated(t)
	subject := p.subject(deployAud)
	answered := p.tokensWith(map[string]string{deployTool: subject})
	require.Equal(t, http.StatusOK, answered.status, answered.raw)
	var tokens access.SessionTokens
	require.NoError(t, json.Unmarshal([]byte(answered.raw), &tokens))
	assert.Len(t, tokens.Tools, 2, "a token for github and for deploy")
	h.issuer.mu.Lock()
	assert.Equal(t, map[string]string{deployTool: subject}, h.issuer.subjects)
	h.issuer.mu.Unlock()
	assert.NotContains(t, h.log.String(), subject, "no subject is logged")
}

func TestTokens_AnswersAFederatedToolWithNoSubjectWaitingForGatewayAndIssuesNothing(t *testing.T) {
	h, p := federated(t)
	for name, body := range map[string]map[string]string{"no body": nil, "no subject for deploy": {}} {
		refused := p.tokensWith(body)
		assert.Equal(t, http.StatusServiceUnavailable, refused.status, name)
		assert.Equal(t, access.CodeWaitingForGateway, refused.code, name)
	}
	h.issuer.mu.Lock()
	assert.Empty(t, h.issuer.issued, "no token is issued, the model's among them")
	h.issuer.mu.Unlock()
}

func TestWorkspaceAndTokens_WaitForGatewayWithRetryAfterUntilThePlaceHoldsAViewOfTheBotsTools(t *testing.T) {
	h, p := federated(t)
	h.issuer.mu.Lock()
	h.issuer.toolsErr = workspaceaccess.RetryError{Err: workspaceaccess.ErrToolsNotKnown, Wait: 3 * time.Second}
	h.issuer.mu.Unlock()

	for name, refused := range map[string]answered{
		"WS-1":  p.acquire(),
		"WS-2":  p.call(http.MethodGet, mainPath, nil),
		"TOK-1": p.tokensWith(map[string]string{deployTool: p.subject(deployAud)}),
	} {
		assert.Equal(t, http.StatusServiceUnavailable, refused.status, "%s: %s", name, refused.raw)
		assert.Equal(t, access.CodeWaitingForGateway, refused.code, name)
		assert.Equal(t, "3", refused.header.Get(access.HeaderRetryAfter), name)
	}
	h.issuer.mu.Lock()
	assert.Empty(t, h.issuer.issued, "no token is issued, the model's among them")
	h.issuer.toolsErr = nil
	h.issuer.mu.Unlock()

	assert.NotEmpty(t, workspaceOf(t, p.acquire()).Tools, "control: once the place holds them")
	answered := p.tokensWith(map[string]string{deployTool: p.subject(deployAud)})
	assert.Equal(t, http.StatusOK, answered.status, "control: once the place holds them: %s", answered.raw)
}

func TestWorkspace_AsksThePlaceNoToolOfABotThatDeclaresNoneAndNoTrustWhereItHoldsNone(t *testing.T) {
	h := newHarness(t, options{})
	declared := h.bot()
	h.toolless(declared)
	p := h.instance(declared)
	p.running()
	h.issuer.mu.Lock()
	h.issuer.toolTrust = "not a root"
	h.issuer.mu.Unlock()

	assert.Empty(t, workspaceOf(t, p.call(http.MethodGet, mainPath, nil)).Tools)
	assert.Equal(t, http.StatusOK, p.tokens().status)
	h.issuer.mu.Lock()
	assert.Zero(t, h.issuer.toolsAsked, "a Bot that declares no tool has the place asked for none")
	assert.Zero(t, h.issuer.trustAsked, "nor the tool proxy's trust read")
	h.issuer.catalog = nil
	h.issuer.mu.Unlock()

	other := h.bot()
	q := h.instance(other)
	q.running()
	assert.Empty(t, workspaceOf(t, q.call(http.MethodGet, mainPath, nil)).Tools,
		"a Bot that declares a tool the place holds none of")
	h.issuer.mu.Lock()
	defer h.issuer.mu.Unlock()
	assert.Positive(t, h.issuer.toolsAsked, "control: the place is asked for its tools")
	assert.Zero(t, h.issuer.trustAsked, "answers no trust, so reads none")
}

func TestTokens_AnswersNoToolTokenItsIssuerAnsweredEmpty(t *testing.T) {
	h, p := federated(t)
	h.issuer.mu.Lock()
	h.issuer.emptyTool = true
	h.issuer.mu.Unlock()
	refused := p.tokensWith(map[string]string{deployTool: p.subject(deployAud)})
	assert.NotEqual(t, http.StatusOK, refused.status, "an empty tool token is answered: %s", refused.raw)

	h.issuer.mu.Lock()
	h.issuer.emptyTool = false
	h.issuer.mu.Unlock()
	answered := p.tokensWith(map[string]string{deployTool: p.subject(deployAud)})
	assert.Equal(t, http.StatusOK, answered.status, "control: %s", answered.raw)
}

func TestTokens_RefusesASubjectTOK1DoesNotTake(t *testing.T) {
	h, p := federated(t)
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	foreign := func() string {
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: other},
			(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "sa-key"))
		require.NoError(t, err)
		now := time.Now()
		raw, err := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: issuerURL, Subject: "system:serviceaccount:" + watched + ":" + mira, Audience: jwt.Audience{deployAud},
			IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(10 * time.Minute)),
		}).Serialize()
		require.NoError(t, err)
		return raw
	}
	now := time.Now()
	own := func(change ...claimChange) string { return p.subject(deployAud, change...) }
	ofPod := func(name, uid string) string { return p.h.credential(watched, name, uid, audiences(deployAud)) }
	lives := func(from, to time.Duration) claimChange { return times(now.Add(from), jwt.NewNumericDate(now.Add(to))) }
	for name, subjects := range map[string]map[string]string{
		"a subject for a secretRef tool":                 {deployTool: own(), githubTool: own()},
		"one of no audience for one":                     {deployTool: own(), githubTool: p.subject("")},
		"a subject for a tool not answered":              {deployTool: own(), "undeclared": own()},
		"a subject of no token":                          {deployTool: ""},
		"another audience":                               {deployTool: p.subject("other.example.com")},
		"the tool's audience among others":               {deployTool: own(audiences(deployAud, "other.example.com"))},
		"another Pod's":                                  {deployTool: ofPod(p.podName, "another-uid")},
		"another Pod of the name's":                      {deployTool: ofPod("mira-other", p.pod.UID)},
		"another ServiceAccount's":                       {deployTool: own(subjectOf("system:serviceaccount:" + watched + ":other"))},
		"one of no exp":                                  {deployTool: own(times(now, nil))},
		"one living past an hour":                        {deployTool: own(lives(0, 2*time.Hour))},
		"one expired":                                    {deployTool: own(lives(-time.Hour, -time.Minute))},
		"one not signed by the API server":               {deployTool: foreign()},
		"one above 16 KiB":                               {deployTool: strings.Repeat("a", access.MaxSubjectBytes+1)},
		"one signed and above 16 KiB":                    {deployTool: own(padded(access.MaxSubjectBytes))},
		"one bound to another ServiceAccount of the Pod": {deployTool: own(boundAccount("other"))},
		"another ServiceAccount's, bound to it":          {deployTool: own(subjectOf("system:serviceaccount:"+watched+":other"), boundAccount("other"))},
		"one that is no JWT":                             {deployTool: "not-a-jwt"},
	} {
		refused := p.tokensWith(subjects)
		assert.Equal(t, http.StatusBadRequest, refused.status, "%s: %s", name, refused.raw)
		assert.Equal(t, access.CodeInvalid, refused.code, name)
		for _, subject := range subjects {
			if subject != "" {
				assert.NotContains(t, refused.raw, subject, name)
			}
		}
	}
	unknown := map[string]any{"subjects": map[string]string{}, "extra": 1}
	refused := p.call(http.MethodPost, mainPath+access.TokensSuffix, unknown)
	assert.Equal(t, http.StatusBadRequest, refused.status, "a body of a member TokensRequest does not name")
	h.issuer.mu.Lock()
	assert.Empty(t, h.issuer.issued, "no token is issued for a refused call")
	h.issuer.mu.Unlock()
	answered := p.tokensWith(map[string]string{deployTool: own()})
	assert.Equal(t, http.StatusOK, answered.status,
		"control: the caller's own token of the tool's audience: %s", answered.raw)
}

// padded pads a token's claims past size bytes.
func padded(size int) claimChange {
	return func(_ *jwt.Claims, kubernetesIO map[string]any) { kubernetesIO["padding"] = strings.Repeat("a", size) }
}

// boundAccount names the ServiceAccount of name in the token's kubernetes.io claim.
func boundAccount(name string) claimChange {
	return func(_ *jwt.Claims, kubernetesIO map[string]any) {
		kubernetesIO["serviceaccount"] = map[string]string{nameClaim: name, uidClaim: "sa-uid-" + name}
	}
}

func audiences(names ...string) claimChange {
	return func(claims *jwt.Claims, _ map[string]any) { claims.Audience = names }
}

func subjectOf(sub string) claimChange {
	return func(claims *jwt.Claims, _ map[string]any) { claims.Subject = sub }
}

func times(issued time.Time, expiry *jwt.NumericDate) claimChange {
	return func(claims *jwt.Claims, _ map[string]any) {
		claims.IssuedAt, claims.NotBefore, claims.Expiry = jwt.NewNumericDate(issued), jwt.NewNumericDate(issued), expiry
	}
}
