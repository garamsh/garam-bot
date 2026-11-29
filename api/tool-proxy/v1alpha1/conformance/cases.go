package conformance

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

var cases = []testCase{
	{"T-1/both surfaces serve TLS 1.2 or later, and refuse an older handshake", tlsVersions},
	{"T-2/each surface answers the other's paths and any other 404, and sends nothing on", surfacesApart},
	{"T-3/a body naming a member it does not know, one twice, or more than one object is refused", bodyRefused},
	{"T-4/the Bearer scheme is taken in any case", bearerAnyCase},
	{"ISS-1/an issuer's credential that is missing, foreign, altered, expired, not yet issued, of another audience or of two, or past an hour is refused", credentialRefused},
	{"ISS-1/a credential naming no issuer the proxy serves is forbidden", issuerForbidden},
	{"ISS-2/a request missing a member or above its bounds is refused", requestBounds},
	{"ISS-2/a bot the place does not hold, one made again, or a tool it does not declare is unknown", unknownTool},
	{"ISS-2/a garam tool is unsupported", garamUnsupported},
	{"ISS-2/a subject for a tool that is not federated, or none for one that is, is refused", subjectRules},
	{"ISS-3/the issue surface refuses its path and method, then the credential, the issuer, the limit, the body, the tool, the subject and the exchange", issueOrder},
	{"DECL-2/a tool whose server or token URL is not https or names its host by number is unsupported, and sent nothing", toolURLRefused},
	{"TOKEN-1/a token lives at most an hour and is refused once it expires", tokenLife},
	{"TOKEN-2/a secretRef tool's token issued before a restart is taken after it", tokenAcrossRestart},
	{"FED-1/a federated tool's subject is exchanged as RFC 8693 states, and the exchanged token is the tool's credential", federatedExchange},
	{"FED-1/an exchange refused, redirected, unreachable, or answered with no Bearer token is answered exchange_failed and issues nothing", exchangeFailed},
	{"FED-1/a federated tool's token expires no later than its exchanged token, and is refused past it", federatedLife},
	{"TOKEN-1/a federated tool's token lives at most an hour whatever expires_in its exchanged token carries", federatedCapped},
	{"FED-2/a second issue for a federated tool replaces the token held for it", heldReplaced},
	{"FED-2/a federated tool whose exchanged token is lost is answered 503 and sent nowhere until it is issued again", federatedLost},
	{"CALL-1/a path below a tool, a path of no tool and another method are refused and sent nowhere", callPath},
	{"CALL-2/a call with no token, one not issued, one altered or one expired is refused with a Bearer challenge", callTokenRefused},
	{"CALL-2/a token of another tool, or of a bot or tool the place no longer holds, is forbidden", callForbidden},
	{"CALL-3/a call is forwarded with its method and body, no header but MCP's own, the tool's credential and the transport's", callForwarded},
	{"CALL-3/the server's answer is passed on with its status and headers, its cookies dropped", answerPassed},
	{"CALL-3/a call's trailers reach no server, and its Host is the tool's server's", callTrailersAndHost},
	{"CALL-3/a server's 1xx answers and trailers reach no harness", answerNoExtras},
	{"CALL-3/a server's 202 and 404 pass with their status, its WWW-Authenticate dropped", statusPassed},
	{"CALL-3/a streamed answer is passed on as each part arrives", streamPassed},
	{"CALL-3/a secretRef credential the place changes is the one sent next, and one it removes is answered 503", secretChanged},
	{"CALL-4/a server's redirect is answered 502 and no call reaches its Location, nor does a hang-up", redirectRefused},
	{"CALL-4/a server or issuer that never answers its TLS handshake, or never reads the call's body, is answered within the header timeout", upstreamStalled},
	{"CALL-5/a body above 4 MiB is refused and sent nowhere, and one of 4 MiB is forwarded", bodySize},
	{"CALL-6/a server that hangs up in the middle of a stream breaks the answer off", streamBroken},
	{"CALL-7/the tool surface refuses the path and method, then the token, the tool, the limit, the size and the credential", callOrder},
	{"LIMIT-1/a bot past its limit is answered 429 alone, and sent nowhere", limitBot},
	{"LIMIT-2/an issuer past its limit is answered 429", limitIssuer},
	{"SEC-1/no answer of the proxy's own carries a credential, a token or a subject", secretsNotAnswered},
	{"SEC-4/a server or token URL whose name resolves to a loopback address the place does not allow is answered 502 and sent nothing", dialRefused},
}

// The names the suite gives the tools of each bot it places.
const (
	secretTool    = "github"
	otherTool     = "search"
	federatedTool = "deploy"
	garamTool     = "calendar"
)

// secretOf is the secretRef credential of a bot's tool, marked so SEC-1 can look for it.
func secretOf(uid, tool string) string { return "conformance-tool-secret-" + uid + "-" + tool }

// subjectOf is a subject the suite sends for a bot, marked so SEC-1 can look for it.
func subjectOf(uid string) string { return "conformance-subject-" + uid }

// place holds a bot of uid with a secretRef tool, a second one, a federated tool and a garam tool.
func (e *env) place(t *testing.T, uid string) Bot {
	t.Helper()
	bot := Bot{Namespace: "conformance", Name: "bot-" + uid, UID: uid, Tools: []Tool{
		{Name: secretTool, Server: e.tools.server(secretTool), Secret: secretOf(uid, secretTool)},
		{Name: otherTool, Server: e.tools.server(otherTool), Secret: secretOf(uid, otherTool)},
		{Name: federatedTool, Server: e.tools.server(federatedTool), Federated: &Federated{
			TokenURL: e.issuer.tokenURL(), Audience: "conformance.example.com", Scope: "deploy:read deploy:write",
		}},
		{Name: garamTool, Server: e.tools.server(garamTool)},
	}}
	e.SetBot(bot)
	return bot
}

// refused asserts a refusal of status and code.
func refused(t *testing.T, a answer, status int, code v1alpha1.Code, msgAndArgs ...any) {
	t.Helper()
	assert.Equal(t, status, a.status, append(msgAndArgs, string(a.body))...)
	assert.Equal(t, code, a.code, msgAndArgs...)
	assert.Contains(t, v1alpha1.Codes, a.code, msgAndArgs...)
	assert.True(t, a.refusal, append([]any{"the refusal is no ErrorBody of application/json: "}, msgAndArgs...)...)
}

// retryAfter asserts a Retry-After of a whole number of seconds, at least 1 (LIMIT-1, LIMIT-2).
func retryAfter(t *testing.T, a answer) {
	t.Helper()
	seconds, err := strconv.Atoi(a.header.Get(v1alpha1.HeaderRetryAfter))
	assert.NoError(t, err, "Retry-After is no whole number of seconds")
	assert.GreaterOrEqual(t, seconds, 1, "Retry-After is below a second")
}

func tlsVersions(t *testing.T, e *env) {
	transport, ok := e.Client.Transport.(*http.Transport)
	require.True(t, ok && transport.TLSClientConfig != nil, "the subject's client carries no TLS configuration to read its roots from")
	for _, base := range []string{e.ToolBase, e.IssueBase} {
		u, err := url.Parse(base)
		require.NoError(t, err)
		config := transport.TLSClientConfig.Clone()
		config.MinVersion, config.MaxVersion = tls.VersionTLS12, 0
		conn, err := tls.Dial("tcp", u.Host, config)
		require.NoError(t, err, "control: TLS 1.2 or later to %s", base)
		_ = conn.Close()
		config.MinVersion, config.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
		if conn, err := tls.Dial("tcp", u.Host, config); err == nil {
			_ = conn.Close()
			t.Errorf("%s takes a TLS 1.1 handshake", base)
		}
	}
}

// sentNothing asserts no tool server took a call since before.
func (e *env) sentNothing(t *testing.T, before int, msgAndArgs ...any) {
	t.Helper()
	assert.Len(t, e.tools.taken(), before, msgAndArgs...)
}

func surfacesApart(t *testing.T, e *env) {
	bot := e.place(t, "apart")
	token := e.token(t, bot, secretTool, "").Token
	credential := e.credential(t, CredentialOptions{})
	refused(t, e.do(t, http.MethodPost, e.IssueBase+v1alpha1.ToolsPath+secretTool, token, strings.NewReader(initialize), nil),
		http.StatusNotFound, v1alpha1.CodeNotFound, "a tool on the issue surface")
	refused(t, e.do(t, http.MethodPost, e.ToolBase+v1alpha1.TokensPath, credential,
		bytes.NewReader(mustJSON(t, request(bot, secretTool, ""))), nil), http.StatusNotFound, v1alpha1.CodeNotFound, "tool-tokens on the tool surface")
	for _, path := range []string{"/", "/elsewhere", v1alpha1.PathPrefix, v1alpha1.PathPrefix + "other", v1alpha1.TokensPath + "/", v1alpha1.TokensPath + "/more"} {
		refused(t, e.do(t, http.MethodPost, e.ToolBase+path, token, nil, nil), http.StatusNotFound, v1alpha1.CodeNotFound, "tool surface %s", path)
		refused(t, e.do(t, http.MethodPost, e.IssueBase+path, credential, nil, nil), http.StatusNotFound, v1alpha1.CodeNotFound, "issue surface %s", path)
	}
	e.sentNothing(t, 0)
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, token).status, "control: the tool on its own surface")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	encoded, err := json.Marshal(v)
	require.NoError(t, err)
	return encoded
}

func bodyRefused(t *testing.T, e *env) {
	e.place(t, "body")
	credential := e.credential(t, CredentialOptions{})
	identity := `"namespace":"conformance","name":"bot-body","uid":"body","tool":"github"`
	for name, body := range map[string]string{
		"a member it does not know":     `{` + identity + `,"scope":"x"}`,
		"a member in another case":      `{"NAMESPACE":"conformance","name":"bot-body","uid":"body","tool":"github"}`,
		"a member named twice":          `{` + identity + `,"tool":"search"}`,
		"something after its object":    `{` + identity + `}{}`,
		"no object":                     `[` + `"github"` + `]`,
		"a member that is not a string": `{"namespace":"conformance","name":"bot-body","uid":"body","tool":1}`,
		"an empty body":                 ``,
	} {
		refused(t, e.issue(t, credential, []byte(body)), http.StatusBadRequest, v1alpha1.CodeInvalid, name)
	}
	assert.Equal(t, http.StatusOK, e.issue(t, credential, []byte(`{`+identity+`}`)).status, "control: the body whole")
}

func bearerAnyCase(t *testing.T, e *env) {
	bot := e.place(t, "bearer")
	credential := e.credential(t, CredentialOptions{})
	for _, scheme := range []string{"bearer", "BEARER"} {
		a := e.do(t, http.MethodPost, e.IssueBase+v1alpha1.TokensPath, "", bytes.NewReader(mustJSON(t, request(bot, secretTool, ""))),
			http.Header{"Authorization": {scheme + " " + credential}})
		require.Equal(t, http.StatusOK, a.status, "issue with %s: %s", scheme, a.body)
		var token v1alpha1.ToolToken
		require.NoError(t, json.Unmarshal(a.body, &token))
		call := e.do(t, http.MethodPost, e.toolURL(secretTool), "", strings.NewReader(initialize),
			http.Header{"Authorization": {scheme + " " + token.Token}, "Content-Type": {"application/json"}})
		assert.Equal(t, http.StatusOK, call.status, "call with %s: %s", scheme, call.body)
	}
}

func credentialRefused(t *testing.T, e *env) {
	bot := e.place(t, "credential")
	good := e.credential(t, CredentialOptions{})
	for name, credential := range map[string]string{
		"missing":                "",
		"foreign":                e.credential(t, CredentialOptions{Foreign: true}),
		"altered":                alter(good),
		"expired":                e.credential(t, CredentialOptions{Expired: true}),
		"of another audience":    e.credential(t, CredentialOptions{Audience: "garam-model-gateway"}),
		"of its own and another": e.credential(t, CredentialOptions{AlsoAudience: "garam-model-gateway"}),
		"expired 30 s ago":       e.credential(t, CredentialOptions{Shift: -10*time.Minute - 30*time.Second}),
		"issued 5 min ahead":     e.credential(t, CredentialOptions{Shift: 5 * time.Minute}),
		"past an hour":           e.credential(t, CredentialOptions{Life: v1alpha1.MaxTokenLife + time.Minute}),
	} {
		refused(t, e.issue(t, credential, request(bot, secretTool, "")), http.StatusUnauthorized, v1alpha1.CodeInvalidCredential, name)
	}
	assert.Equal(t, http.StatusOK, e.issue(t, good, request(bot, secretTool, "")).status, "control: the credential the place issues")
}

// alter changes a character in the middle of a token, its signature's part where it is a JWT.
func alter(token string) string {
	b := []byte(token)
	i := len(b) - 5
	if b[i] == 'A' {
		b[i] = 'B'
	} else {
		b[i] = 'A'
	}
	return string(b)
}

func issuerForbidden(t *testing.T, e *env) {
	bot := e.place(t, "issuer")
	refused(t, e.issue(t, e.credential(t, CredentialOptions{Issuer: "system:serviceaccount:elsewhere:someone"}), request(bot, secretTool, "")),
		http.StatusForbidden, v1alpha1.CodeForbidden)
}

func requestBounds(t *testing.T, e *env) {
	bot := e.place(t, "bounds")
	credential := e.credential(t, CredentialOptions{})
	long := strings.Repeat("n", v1alpha1.MaxIdentity+1)
	for name, r := range map[string]v1alpha1.TokenRequest{
		"no namespace":           {Name: bot.Name, UID: bot.UID, Tool: secretTool},
		"no name":                {Namespace: bot.Namespace, UID: bot.UID, Tool: secretTool},
		"no uid":                 {Namespace: bot.Namespace, Name: bot.Name, Tool: secretTool},
		"no tool":                {Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID},
		"a name above 253":       {Namespace: bot.Namespace, Name: long, UID: bot.UID, Tool: secretTool},
		"a tool above 253":       {Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tool: long},
		"a subject above 16 KiB": request(bot, federatedTool, strings.Repeat("s", v1alpha1.MaxSubjectBytes+1)),
	} {
		refused(t, e.issue(t, credential, r), http.StatusBadRequest, v1alpha1.CodeInvalid, name)
	}
	assert.Empty(t, e.issuer.taken(), "a subject above its bound is exchanged")
	assert.Equal(t, http.StatusOK, e.issue(t, credential, request(bot, federatedTool, strings.Repeat("s", v1alpha1.MaxSubjectBytes))).status,
		"control: a subject of 16 KiB")
}

func unknownTool(t *testing.T, e *env) {
	bot := e.place(t, "known")
	gone := e.place(t, "gone")
	e.RemoveBot(gone.UID)
	credential := e.credential(t, CredentialOptions{})
	again := bot
	again.UID = "known-again"
	for name, r := range map[string]v1alpha1.TokenRequest{
		"a bot the place does not hold":   request(Bot{Namespace: "conformance", Name: "nobody", UID: "nobody"}, secretTool, ""),
		"a bot it no longer holds":        request(gone, secretTool, ""),
		"a bot of its name made again":    request(again, secretTool, ""),
		"a bot of another namespace":      request(Bot{Namespace: "elsewhere", Name: bot.Name, UID: bot.UID}, secretTool, ""),
		"a tool the bot does not declare": request(bot, "undeclared", ""),
	} {
		refused(t, e.issue(t, credential, r), http.StatusUnprocessableEntity, v1alpha1.CodeUnknownTool, name)
	}
	assert.Equal(t, http.StatusOK, e.issue(t, credential, request(bot, secretTool, "")).status, "control: a tool the bot declares")
}

func garamUnsupported(t *testing.T, e *env) {
	bot := e.place(t, "garam")
	refused(t, e.issue(t, e.credential(t, CredentialOptions{}), request(bot, garamTool, "")),
		http.StatusUnprocessableEntity, v1alpha1.CodeUnsupported)
}

func subjectRules(t *testing.T, e *env) {
	bot := e.place(t, "subject")
	credential := e.credential(t, CredentialOptions{})
	refused(t, e.issue(t, credential, request(bot, secretTool, subjectOf(bot.UID))), http.StatusBadRequest, v1alpha1.CodeInvalid,
		"a subject for a secretRef tool")
	refused(t, e.issue(t, credential, request(bot, federatedTool, "")), http.StatusBadRequest, v1alpha1.CodeInvalid,
		"no subject for a federated tool")
	assert.Empty(t, e.issuer.taken(), "a refused request is exchanged")
	assert.Equal(t, http.StatusOK, e.issue(t, credential, request(bot, federatedTool, subjectOf(bot.UID))).status,
		"control: a subject for the federated tool")
}

func issueOrder(t *testing.T, e *env) {
	bot := e.place(t, "order")
	bad, other := alter(e.credential(t, CredentialOptions{})), e.credential(t, CredentialOptions{Issuer: "system:serviceaccount:elsewhere:someone"})
	good := e.credential(t, CredentialOptions{})
	notABody := []byte(`{"tool":`)
	refused(t, e.do(t, http.MethodPost, e.IssueBase+v1alpha1.PathPrefix+"model-tokens", bad, bytes.NewReader(notABody), nil),
		http.StatusNotFound, v1alpha1.CodeNotFound, "the path before the credential")
	refused(t, e.do(t, http.MethodGet, e.IssueBase+v1alpha1.TokensPath, bad, nil, nil),
		http.StatusMethodNotAllowed, v1alpha1.CodeInvalid, "the method before the credential")
	refused(t, e.issue(t, bad, notABody), http.StatusUnauthorized, v1alpha1.CodeInvalidCredential, "the credential before the body")
	refused(t, e.issue(t, other, notABody), http.StatusForbidden, v1alpha1.CodeForbidden, "the issuer before the body")
	refused(t, e.issue(t, good, []byte(`{"namespace":"conformance","name":"x","uid":"x","tool":"undeclared","extra":""}`)),
		http.StatusBadRequest, v1alpha1.CodeInvalid, "the body before the tool")
	refused(t, e.issue(t, good, request(bot, "undeclared", subjectOf(bot.UID))), http.StatusUnprocessableEntity, v1alpha1.CodeUnknownTool,
		"the tool before the subject")
	e.issuer.set(func(i *issuer) { i.refuse = true })
	refused(t, e.issue(t, good, request(bot, secretTool, subjectOf(bot.UID))), http.StatusBadRequest, v1alpha1.CodeInvalid,
		"the subject before the exchange")
	refused(t, e.issue(t, good, request(bot, federatedTool, subjectOf(bot.UID))), http.StatusBadGateway, v1alpha1.CodeExchangeFailed,
		"the exchange last")
	assert.Len(t, e.issuer.taken(), 1, "a call refused before its exchange reached the issuer")
	var forbidden answer
	for range e.Limits.IssuerBurst + 1 {
		forbidden = e.issue(t, other, notABody)
	}
	refused(t, forbidden, http.StatusForbidden, v1alpha1.CodeForbidden, "the issuer before the limit")
	for range e.Limits.IssuerBurst {
		e.issue(t, good, request(bot, secretTool, ""))
	}
	limited := e.issue(t, good, notABody)
	refused(t, limited, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "the limit before the body")
	retryAfter(t, limited)
}

func tokenLife(t *testing.T, e *env) {
	bot := e.place(t, "life")
	token := e.token(t, bot, secretTool, "")
	assert.Positive(t, token.ExpiresIn)
	assert.LessOrEqual(t, token.ExpiresIn, int64(3600))
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, token.Token).status, "a token within its life")
	e.Advance(time.Duration(token.ExpiresIn)*time.Second + time.Second)
	refused(t, e.call(t, secretTool, token.Token), http.StatusUnauthorized, v1alpha1.CodeInvalidToken, "a token past its life")
}

func tokenAcrossRestart(t *testing.T, e *env) {
	if e.Restart == nil {
		t.Skip("the subject gives no Restart")
	}
	bot := e.place(t, "restart")
	token := e.token(t, bot, secretTool, "")
	require.NoError(t, e.Restart())
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, token.Token).status)
}

func federatedExchange(t *testing.T, e *env) {
	bot := e.place(t, "federated")
	token := e.token(t, bot, federatedTool, subjectOf(bot.UID))
	exchanges := e.issuer.taken()
	require.Len(t, exchanges, 1, "one exchange for one issue")
	form := exchanges[0].Form
	want := map[string]string{
		"grant_type": v1alpha1.GrantTypeTokenExchange, "subject_token": subjectOf(bot.UID),
		"subject_token_type": v1alpha1.TokenTypeJWT, "audience": "conformance.example.com",
		"scope": "deploy:read deploy:write", "requested_token_type": v1alpha1.TokenTypeAccessToken,
	}
	for name, value := range want {
		assert.Equal(t, []string{value}, form[name], name)
	}
	assert.Len(t, form, len(want), "the exchange carries another member: %v", form)
	assert.Empty(t, exchanges[0].Header.Get("Authorization"), "the exchange carries client authentication")
	for name := range exchanges[0].Header {
		allowed := name == "Content-Type" || slices.ContainsFunc(v1alpha1.TransportHeaders, func(h string) bool { return http.CanonicalHeaderKey(h) == name })
		assert.True(t, allowed, "the exchange carries the header %s", name)
	}
	assert.NotContains(t, headerText(exchanges[0].Header), subjectOf(bot.UID), "a header of the exchange carries the subject")
	assert.Equal(t, "/token", exchanges[0].Path)

	require.Equal(t, http.StatusOK, e.call(t, federatedTool, token.Token).status)
	require.Equal(t, http.StatusOK, e.call(t, federatedTool, token.Token).status)
	taken := e.tools.taken()
	require.Len(t, taken, 2)
	for _, s := range taken {
		assert.Equal(t, "/mcp/"+federatedTool, s.Path)
		assert.Equal(t, "Bearer "+exchangedToken(1), s.Header.Get("Authorization"), "the exchanged token is not the credential")
		assert.NotContains(t, headerText(s.Header)+string(s.Body), subjectOf(bot.UID), "the subject reaches the tool's server")
	}
	assert.Len(t, e.issuer.taken(), 1, "a call exchanges again: the exchanged token is not held")
}

func headerText(h http.Header) string {
	var b strings.Builder
	_ = h.Write(&b)
	return b.String()
}

func exchangeFailed(t *testing.T, e *env) {
	bot := e.place(t, "failed")
	credential := e.credential(t, CredentialOptions{})
	for name, set := range map[string]func(*issuer){
		"refused":    func(i *issuer) { i.refuse, i.redirect = true, false },
		"redirected": func(i *issuer) { i.refuse, i.redirect = false, true },
		"answered 200 with an empty access_token": func(i *issuer) {
			i.redirect, i.answer = false, `{"access_token":"","token_type":"Bearer","expires_in":600}`
		},
		"answered 200 with the token_type N_A": func(i *issuer) {
			i.answer = `{"access_token":"exchanged-not-bearer","issued_token_type":"urn:ietf:params:oauth:token-type:jwt","token_type":"N_A"}`
		},
		"answered 200 with no JSON": func(i *issuer) { i.answer = `exchanged-not-json` },
	} {
		e.issuer.set(set)
		before := len(e.issuer.taken())
		refused(t, e.issue(t, credential, request(bot, federatedTool, subjectOf(bot.UID))), http.StatusBadGateway, v1alpha1.CodeExchangeFailed, name)
		for _, x := range e.issuer.taken()[before:] {
			assert.Equal(t, "/token", x.Path, "%s: a redirect is followed", name)
		}
	}
	unreachable := bot
	unreachable.Tools = []Tool{{Name: federatedTool, Server: e.tools.server(federatedTool), Federated: &Federated{
		TokenURL: "https://localhost:1/token", Audience: "conformance.example.com",
	}}}
	e.SetBot(unreachable)
	refused(t, e.issue(t, credential, request(bot, federatedTool, subjectOf(bot.UID))), http.StatusBadGateway, v1alpha1.CodeExchangeFailed, "unreachable")
	e.sentNothing(t, 0)
}

func federatedLife(t *testing.T, e *env) {
	bot := e.place(t, "short")
	e.issuer.set(func(i *issuer) { i.expiresIn = 600 })
	token := e.token(t, bot, federatedTool, subjectOf(bot.UID))
	assert.Positive(t, token.ExpiresIn)
	assert.LessOrEqual(t, token.ExpiresIn, int64(600), "the tool token outlives its exchanged token")
	e.Advance(601 * time.Second)
	refused(t, e.call(t, federatedTool, token.Token), http.StatusUnauthorized, v1alpha1.CodeInvalidToken, "a call past the exchanged token's life")
	e.sentNothing(t, 0)
}

func heldReplaced(t *testing.T, e *env) {
	bot := e.place(t, "replaced")
	e.token(t, bot, federatedTool, subjectOf(bot.UID))
	second := e.token(t, bot, federatedTool, subjectOf(bot.UID))
	require.Len(t, e.issuer.taken(), 2, "each issue exchanges")
	require.Equal(t, http.StatusOK, e.call(t, federatedTool, second.Token).status)
	taken := e.tools.taken()
	require.Len(t, taken, 1)
	assert.Equal(t, "Bearer "+exchangedToken(2), taken[0].Header.Get("Authorization"), "the first exchange's token is still sent")
}

func federatedLost(t *testing.T, e *env) {
	if e.Restart == nil {
		t.Skip("the subject gives no Restart")
	}
	bot := e.place(t, "lost")
	token := e.token(t, bot, federatedTool, subjectOf(bot.UID))
	require.NoError(t, e.Restart())
	refused(t, e.call(t, federatedTool, token.Token), http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable,
		"a federated tool whose exchanged token the proxy lost")
	e.sentNothing(t, 0)
	again := e.token(t, bot, federatedTool, subjectOf(bot.UID))
	assert.Equal(t, http.StatusOK, e.call(t, federatedTool, again.Token).status, "control: issued again")
}

func callPath(t *testing.T, e *env) {
	bot := e.place(t, "path")
	token := e.token(t, bot, secretTool, "").Token
	for _, path := range []string{
		v1alpha1.ToolsPath + secretTool + "/", v1alpha1.ToolsPath + secretTool + "/more", v1alpha1.ToolsPath,
		v1alpha1.ToolsPath + "%67ithub", v1alpha1.ToolsPath + "./" + secretTool, "/" + v1alpha1.Version + "/tools//" + secretTool,
	} {
		refused(t, e.do(t, http.MethodPost, e.ToolBase+path, token, strings.NewReader(initialize), nil), http.StatusNotFound, v1alpha1.CodeNotFound, path)
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		a := e.do(t, method, e.toolURL(secretTool), token, nil, nil)
		if method == http.MethodHead {
			// A HEAD answer carries no body, so its code cannot be read.
			assert.Equal(t, http.StatusMethodNotAllowed, a.status, method)
			continue
		}
		refused(t, a, http.StatusMethodNotAllowed, v1alpha1.CodeInvalid, method)
	}
	e.sentNothing(t, 0)
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, token).status, "control: the tool's URL")
}

func callTokenRefused(t *testing.T, e *env) {
	bot := e.place(t, "token")
	token := e.token(t, bot, secretTool, "").Token
	expiring := e.token(t, bot, otherTool, "")
	for name, presented := range map[string]string{
		"no token":   "",
		"not issued": "not-a-token-the-proxy-issued",
		"altered":    alter(token),
	} {
		a := e.call(t, secretTool, presented)
		refused(t, a, http.StatusUnauthorized, v1alpha1.CodeInvalidToken, name)
		assert.True(t, strings.HasPrefix(strings.ToLower(a.header.Get(v1alpha1.HeaderAuthenticate)), "bearer"), "%s: no Bearer challenge", name)
	}
	e.Advance(time.Duration(expiring.ExpiresIn)*time.Second + time.Second)
	a := e.call(t, otherTool, expiring.Token)
	refused(t, a, http.StatusUnauthorized, v1alpha1.CodeInvalidToken, "expired")
	assert.True(t, strings.HasPrefix(strings.ToLower(a.header.Get(v1alpha1.HeaderAuthenticate)), "bearer"), "expired: no Bearer challenge")
	e.sentNothing(t, 0)
}

func callForbidden(t *testing.T, e *env) {
	bot := e.place(t, "forbidden")
	token := e.token(t, bot, secretTool, "").Token
	refused(t, e.call(t, otherTool, token), http.StatusForbidden, v1alpha1.CodeForbidden, "another tool's path")
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, token).status, "control: its own tool")
	before := len(e.tools.taken())

	fewer := bot
	fewer.Tools = slices.DeleteFunc(slices.Clone(bot.Tools), func(tool Tool) bool { return tool.Name == secretTool })
	e.SetBot(fewer)
	refused(t, e.call(t, secretTool, token), http.StatusForbidden, v1alpha1.CodeForbidden, "a tool its bot no longer declares")
	e.SetBot(bot)
	e.RemoveBot(bot.UID)
	refused(t, e.call(t, secretTool, token), http.StatusForbidden, v1alpha1.CodeForbidden, "a bot the place no longer holds")
	e.sentNothing(t, before)
}

func callForwarded(t *testing.T, e *env) {
	bot := e.place(t, "forward")
	token := e.token(t, bot, secretTool, "").Token
	header := http.Header{
		"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"},
		"Mcp-Session-Id": {"session-1"}, "Mcp-Protocol-Version": {"2025-06-18"}, "Last-Event-Id": {"event-7"},
		"Cookie": {"workspace=1"}, "X-Forwarded-For": {"10.0.0.9"}, "Forwarded": {"for=10.0.0.9"},
		"Proxy-Authorization": {"Basic d29ya3NwYWNl"}, "X-Api-Key": {"workspace-key"}, "X-Custom": {"workspace"},
		"User-Agent": {"conformance-workspace-agent"}, "Accept-Encoding": {"conformance-workspace-encoding"},
	}
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(initialize)
		}
		before := len(e.tools.taken())
		a := e.do(t, method, e.toolURL(secretTool)+"?query=dropped", token, body, header)
		require.Equal(t, http.StatusOK, a.status, "%s: %s", method, a.body)
		taken := e.tools.taken()
		require.Len(t, taken, before+1, method)
		s := taken[before]
		assert.Equal(t, method, s.Method)
		assert.Equal(t, "/mcp/"+secretTool, s.Path)
		assert.Empty(t, s.Query, "%s: the query is forwarded", method)
		if method == http.MethodPost {
			assert.Equal(t, initialize, string(s.Body))
		}
		assert.Equal(t, "Bearer "+secretOf(bot.UID, secretTool), s.Header.Get("Authorization"), "%s: the tool's credential", method)
		for _, name := range v1alpha1.ForwardedHeaders {
			assert.Equal(t, header.Values(name), s.Header.Values(name), "%s: %s", method, name)
		}
		for name := range s.Header {
			allowed := name == "Authorization" || slices.ContainsFunc(append(slices.Clone(v1alpha1.ForwardedHeaders), v1alpha1.TransportHeaders...),
				func(h string) bool { return http.CanonicalHeaderKey(h) == name })
			assert.True(t, allowed, "%s: the header %s reaches the tool's server", method, name)
		}
		assert.NotContains(t, headerText(s.Header), token, "%s: the tool token reaches the tool's server", method)
		assert.NotContains(t, headerText(s.Header), "conformance-workspace-", "%s: the call's own User-Agent or Accept-Encoding reaches the tool's server", method)
	}
}

func answerPassed(t *testing.T, e *env) {
	bot := e.place(t, "answer")
	a := e.call(t, secretTool, e.token(t, bot, secretTool, "").Token)
	require.Equal(t, http.StatusOK, a.status)
	assert.Equal(t, "session-1", a.header.Get("Mcp-Session-Id"))
	assert.Equal(t, "answered", a.header.Get("X-Tool-Server"))
	assert.Empty(t, a.header.Values("Set-Cookie"), "the server's cookie is passed on")
	assert.Contains(t, string(a.body), `"serverInfo"`)
}

func statusPassed(t *testing.T, e *env) {
	bot := e.place(t, "status")
	token := e.token(t, bot, secretTool, "").Token
	for _, status := range []int{http.StatusAccepted, http.StatusNotFound} {
		e.tools.next(&script{status: status})
		a := e.call(t, secretTool, token)
		assert.Equal(t, status, a.status, "the server's status is not passed on")
		assert.False(t, a.refusal, "%d: the server's answer is answered as the proxy's own refusal", status)
		assert.Equal(t, "session-1", a.header.Get("Mcp-Session-Id"), "%d", status)
		assert.Empty(t, a.header.Values("WWW-Authenticate"), "%d: the server's WWW-Authenticate is passed on", status)
	}
}

func toolURLRefused(t *testing.T, e *env) {
	bot := e.place(t, "urls")
	token := e.token(t, bot, secretTool, "").Token
	numbered := strings.Replace(e.tools.server(secretTool), "localhost", "127.0.0.1", 1)
	// Hosts that no resolver should take as a name, and some read as 127.0.0.1.
	byNumber := map[string]string{"decimal": "2130706433", "short": "127.1", "hexadecimal": "0x7f000001"}
	held := Bot{Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tools: []Tool{
		{Name: secretTool, Server: numbered, Secret: secretOf(bot.UID, secretTool)},
		{Name: otherTool, Server: strings.Replace(e.tools.server(otherTool), "https://", "http://", 1), Secret: secretOf(bot.UID, otherTool)},
		{Name: federatedTool, Server: e.tools.server(federatedTool), Federated: &Federated{
			TokenURL: strings.Replace(e.issuer.tokenURL(), "localhost", "[::1]", 1), Audience: "conformance.example.com",
		}},
	}}
	requests := map[string]v1alpha1.TokenRequest{
		"a server at an IP literal":    request(bot, secretTool, ""),
		"a server that is not https":   request(bot, otherTool, ""),
		"a token URL at an IP literal": request(bot, federatedTool, subjectOf(bot.UID)),
	}
	for name, host := range byNumber {
		held.Tools = append(held.Tools, Tool{
			Name: name, Server: strings.Replace(e.tools.server(name), "localhost", host, 1), Secret: secretOf(bot.UID, name),
		})
		requests["a server at "+host] = request(bot, name, "")
	}
	// Userinfo names a client the tool's issuer is to authenticate, which FED-1 sends none of, so a URL
	// that carries it is held unavailable, not sent with the userinfo dropped.
	userinfo := func(raw string) string { return strings.Replace(raw, "https://", "https://client:client-secret@", 1) }
	held.Tools = append(held.Tools,
		Tool{Name: "serveruser", Server: userinfo(e.tools.server("serveruser")), Secret: secretOf(bot.UID, "serveruser")},
		Tool{Name: "tokenuser", Server: e.tools.server("tokenuser"), Federated: &Federated{
			TokenURL: userinfo(e.issuer.tokenURL()), Audience: "conformance.example.com",
		}},
	)
	requests["a server with userinfo"] = request(bot, "serveruser", "")
	requests["a token URL with userinfo"] = request(bot, "tokenuser", subjectOf(bot.UID))
	e.SetBot(held)
	credential := e.credential(t, CredentialOptions{})
	for name, r := range requests {
		refused(t, e.issue(t, credential, r), http.StatusUnprocessableEntity, v1alpha1.CodeUnsupported, name)
	}
	assert.Empty(t, e.issuer.taken(), "an issuer at an IP literal, or a token URL with userinfo, is sent the subject")
	refused(t, e.call(t, secretTool, token), http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable,
		"a token issued before the tool's server became an IP literal")
	e.sentNothing(t, 0)
	// Control: the same URLs without userinfo are served.
	served := bot
	served.Tools = []Tool{
		{Name: secretTool, Server: e.tools.server(secretTool), Secret: secretOf(bot.UID, secretTool)},
		{Name: federatedTool, Server: e.tools.server(federatedTool), Federated: &Federated{TokenURL: e.issuer.tokenURL(), Audience: "conformance.example.com"}},
	}
	e.SetBot(served)
	e.token(t, served, federatedTool, subjectOf(bot.UID))
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, e.token(t, served, secretTool, "").Token).status)
}

func streamPassed(t *testing.T, e *env) {
	bot := e.place(t, "stream")
	token := e.token(t, bot, secretTool, "").Token
	hold := make(chan struct{})
	e.tools.next(&script{stream: true, hold: hold})
	request, err := http.NewRequest(http.MethodGet, e.toolURL(secretTool), nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "text/event-stream")
	response, err := e.Client.Do(request)
	if err != nil {
		close(hold)
		require.NoError(t, err)
	}
	defer func() { _ = response.Body.Close() }()
	first := make(chan string, 1)
	reader := bufio.NewReader(response.Body)
	go func() {
		var event strings.Builder
		for {
			line, err := reader.ReadString('\n')
			event.WriteString(line)
			if err != nil || line == "\n" {
				first <- event.String()
				return
			}
		}
	}()
	select {
	case event := <-first:
		assert.Contains(t, event, "data: first")
	case <-time.After(10 * time.Second):
		t.Error("the stream's first event did not arrive before its last was sent: the answer is buffered")
	}
	close(hold)
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Contains(t, string(rest), "data: last")
}

func secretChanged(t *testing.T, e *env) {
	bot := e.place(t, "rotated")
	token := e.token(t, bot, secretTool, "").Token
	e.SetSecret(bot.UID, secretTool, "conformance-tool-secret-rotated")
	require.Equal(t, http.StatusOK, e.call(t, secretTool, token).status)
	taken := e.tools.taken()
	require.NotEmpty(t, taken)
	assert.Equal(t, "Bearer conformance-tool-secret-rotated", taken[len(taken)-1].Header.Get("Authorization"))
	e.SetSecret(bot.UID, secretTool, "")
	refused(t, e.call(t, secretTool, token), http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "a credential the place removed")
	e.sentNothing(t, len(taken))
}

func redirectRefused(t *testing.T, e *env) {
	bot := e.place(t, "redirect")
	token := e.token(t, bot, secretTool, "").Token
	e.tools.next(&script{redirect: true})
	refused(t, e.call(t, secretTool, token), http.StatusBadGateway, v1alpha1.CodeBadGateway, "a redirect")
	for _, s := range e.tools.taken() {
		assert.NotEqual(t, "/redirected", s.Path, "the redirect is followed")
	}
	e.tools.next(&script{hangUp: true})
	refused(t, e.call(t, secretTool, token), http.StatusBadGateway, v1alpha1.CodeBadGateway, "a hang-up")
	unreachable := bot
	unreachable.Tools = []Tool{{Name: secretTool, Server: "https://localhost:1/mcp", Secret: secretOf(bot.UID, secretTool)}}
	e.SetBot(unreachable)
	refused(t, e.call(t, secretTool, token), http.StatusBadGateway, v1alpha1.CodeBadGateway, "an unreachable server")
}

// unsized hides a body's length, so the call carries no Content-Length.
type unsized struct{ io.Reader }

func bodySize(t *testing.T, e *env) {
	bot := e.place(t, "size")
	token := e.token(t, bot, secretTool, "").Token
	above := bytes.Repeat([]byte("x"), v1alpha1.MaxRequestBody+1)
	refused(t, e.do(t, http.MethodPost, e.toolURL(secretTool), token, bytes.NewReader(above), nil),
		http.StatusRequestEntityTooLarge, v1alpha1.CodeTooLarge, "with its Content-Length")
	refused(t, e.do(t, http.MethodPost, e.toolURL(secretTool), token, unsized{bytes.NewReader(above)}, nil),
		http.StatusRequestEntityTooLarge, v1alpha1.CodeTooLarge, "with no Content-Length")
	e.sentNothing(t, 0)
	a := e.do(t, http.MethodPost, e.toolURL(secretTool), token, unsized{bytes.NewReader(above[1:])}, nil)
	assert.Equal(t, http.StatusOK, a.status, "control: a body of 4 MiB")
	taken := e.tools.taken()
	require.Len(t, taken, 1)
	assert.Len(t, taken[0].Body, v1alpha1.MaxRequestBody)
}

func streamBroken(t *testing.T, e *env) {
	bot := e.place(t, "broken")
	token := e.token(t, bot, secretTool, "").Token
	e.tools.next(&script{stream: true, hangUp: true})
	request, err := http.NewRequest(http.MethodGet, e.toolURL(secretTool), nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := e.Client.Do(request)
	if err != nil {
		return // broken before its header: a broken answer too
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	assert.Error(t, err, "the answer ended whole: %q", body)
	assert.NotContains(t, string(body), "data: last")
}

func callOrder(t *testing.T, e *env) {
	bot := e.place(t, "callorder")
	other := e.token(t, bot, otherTool, "").Token
	refused(t, e.do(t, http.MethodPost, e.toolURL(secretTool)+"/more", "not-issued", nil, nil), http.StatusNotFound, v1alpha1.CodeNotFound,
		"the path before the token")
	assert.Equal(t, http.StatusMethodNotAllowed, e.do(t, http.MethodPut, e.toolURL(secretTool), "not-issued", nil, nil).status,
		"the method before the token")
	refused(t, e.do(t, http.MethodPost, e.toolURL(secretTool), "not-issued", bytes.NewReader(bytes.Repeat([]byte("x"), v1alpha1.MaxRequestBody+1)), nil),
		http.StatusUnauthorized, v1alpha1.CodeInvalidToken, "the token before the size")
	refused(t, e.do(t, http.MethodPost, e.toolURL(secretTool), other, bytes.NewReader(bytes.Repeat([]byte("x"), v1alpha1.MaxRequestBody+1)), nil),
		http.StatusForbidden, v1alpha1.CodeForbidden, "the tool before the size")
	e.SetSecret(bot.UID, otherTool, "")
	refused(t, e.do(t, http.MethodPost, e.toolURL(otherTool), other, bytes.NewReader(bytes.Repeat([]byte("x"), v1alpha1.MaxRequestBody+1)), nil),
		http.StatusRequestEntityTooLarge, v1alpha1.CodeTooLarge, "the size before the credential")
	refused(t, e.call(t, otherTool, other), http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "control: the credential refuses")
	for range e.Limits.BotBurst {
		e.call(t, otherTool, other)
	}
	limited := e.do(t, http.MethodPost, e.toolURL(otherTool), other, bytes.NewReader(bytes.Repeat([]byte("x"), v1alpha1.MaxRequestBody+1)), nil)
	refused(t, limited, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "the limit before the size")
	retryAfter(t, limited)
	e.sentNothing(t, 0)
}

func limitBot(t *testing.T, e *env) {
	require.Positive(t, e.Limits.BotBurst)
	bot := e.place(t, "limited")
	calm := e.place(t, "calm")
	token := e.token(t, bot, secretTool, "").Token
	calmToken := e.token(t, calm, secretTool, "").Token
	for i := range e.Limits.BotBurst {
		require.Equal(t, http.StatusOK, e.call(t, secretTool, token).status, "call %d within the burst", i+1)
	}
	before := len(e.tools.taken())
	a := e.call(t, secretTool, token)
	refused(t, a, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "past the burst")
	retryAfter(t, a)
	e.sentNothing(t, before)
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, calmToken).status, "another bot's call takes from its limit")
}

func limitIssuer(t *testing.T, e *env) {
	require.Positive(t, e.Limits.IssuerBurst)
	bot := e.place(t, "issues")
	credential := e.credential(t, CredentialOptions{})
	for i := range e.Limits.IssuerBurst {
		require.Equal(t, http.StatusOK, e.issue(t, credential, request(bot, secretTool, "")).status, "issue %d within the burst", i+1)
	}
	a := e.issue(t, credential, request(bot, secretTool, ""))
	refused(t, a, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "past the burst")
	retryAfter(t, a)
}

func secretsNotAnswered(t *testing.T, e *env) {
	bot := e.place(t, "secrets")
	credential := e.credential(t, CredentialOptions{})
	token := e.token(t, bot, secretTool, "").Token
	federated := e.token(t, bot, federatedTool, subjectOf(bot.UID)).Token
	var answers []answer
	answers = append(answers,
		e.issue(t, alter(credential), request(bot, secretTool, "")),
		e.issue(t, credential, request(bot, secretTool, subjectOf(bot.UID))),
		e.issue(t, credential, request(bot, "undeclared", subjectOf(bot.UID))),
		e.call(t, secretTool, alter(token)),
		e.call(t, otherTool, token),
		e.call(t, otherTool, federated),
	)
	e.issuer.set(func(i *issuer) { i.refuse = true })
	answers = append(answers, e.issue(t, credential, request(bot, federatedTool, subjectOf(bot.UID))))
	e.SetSecret(bot.UID, secretTool, "")
	answers = append(answers, e.call(t, secretTool, token))
	marks := []string{secretOf(bot.UID, secretTool), secretOf(bot.UID, otherTool), subjectOf(bot.UID), exchangedToken(1), token, federated, credential}
	for i, a := range answers {
		require.GreaterOrEqual(t, a.status, 400, "answer %d is no refusal", i)
		text := headerText(a.header) + string(a.body)
		for _, mark := range marks {
			assert.NotContains(t, text, mark, "refusal %d (%d %s) carries a secret", i, a.status, a.code)
		}
	}
}

// dialRefused starts a proxy whose place allows none of the suite's loopback servers, so each name
// the suite gives resolves to an address SEC-4 refuses.
func dialRefused(t *testing.T, allowed *env) {
	bot := allowed.place(t, "dial")
	assert.Equal(t, http.StatusOK, allowed.call(t, secretTool, allowed.token(t, bot, secretTool, "").Token).status,
		"control: a server the place allows is reached")
	e := newEnv(t, allowed.subject, false, 0)
	bot = e.place(t, "dial")
	refused(t, e.call(t, secretTool, e.token(t, bot, secretTool, "").Token), http.StatusBadGateway, v1alpha1.CodeBadGateway,
		"a server at a loopback address")
	e.sentNothing(t, 0, "a server at a loopback address")
	refused(t, e.issue(t, e.credential(t, CredentialOptions{}), request(bot, federatedTool, subjectOf(bot.UID))),
		http.StatusBadGateway, v1alpha1.CodeExchangeFailed, "an issuer at a loopback address")
	assert.Empty(t, e.issuer.taken(), "an issuer at a loopback address is sent the subject")
}

// callTrailersAndHost shows a call's trailers stop at the proxy and the server is sent its own Host.
func callTrailersAndHost(t *testing.T, e *env) {
	bot := e.place(t, "trailers")
	token := e.token(t, bot, secretTool, "").Token
	// The call is chunked, as a body of no known length is, so it can carry trailers.
	trailed := func(rawURL, token, host string) *http.Request {
		request := e.build(t, http.MethodPost, rawURL, token, unsized{strings.NewReader(initialize)},
			http.Header{"Content-Type": {"application/json"}})
		request.Trailer = http.Header{"X-Call-Trailer": {"workspace"}, "Set-Cookie": {"workspace=1"}}
		request.Host = host
		return request
	}
	// Control: a server the call reaches directly sees the trailers, and the Host the call names.
	e.send(t, e.direct(), trailed(e.tools.server(secretTool), "", "workspace.example"))
	direct := e.tools.taken()
	require.Len(t, direct, 1)
	require.Equal(t, "workspace", direct[0].Trailer.Get("X-Call-Trailer"), "the call's trailers did not reach the server it was sent to")
	require.Equal(t, "workspace.example", direct[0].Host, "the call's Host did not reach the server it was sent to")

	a := e.send(t, e.Client, trailed(e.toolURL(secretTool), token, "workspace.example"))
	require.Equal(t, http.StatusOK, a.status, "%s", a.body)
	taken := e.tools.taken()
	require.Len(t, taken, 2)
	assert.Empty(t, taken[1].Trailer, "the call's trailers reach the server")
	assert.Empty(t, taken[1].Header.Values("Trailer"), "the call's Trailer header reaches the server")
	assert.Equal(t, strings.TrimPrefix(e.tools.base, "https://"), taken[1].Host, "the server is not sent its own Host")
	assert.Equal(t, initialize, string(taken[1].Body))
}

// answerNoExtras shows the 1xx answers and trailers of a server stop at the proxy.
func answerNoExtras(t *testing.T, e *env) {
	bot := e.place(t, "extras")
	token := e.token(t, bot, secretTool, "").Token
	// Control: a server's script, answered to the suite directly, shows what the proxy is to hold back.
	e.tools.next(&script{informational: true})
	var early []int
	traced := e.build(t, http.MethodPost, e.tools.server(secretTool), "", strings.NewReader(initialize), nil)
	traced = traced.WithContext(httptrace.WithClientTrace(traced.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, header textproto.MIMEHeader) error {
			if code == http.StatusEarlyHints && header.Get("Set-Cookie") != "" && header.Get("Www-Authenticate") != "" {
				early = append(early, code)
			}
			return nil
		},
	}))
	e.send(t, e.direct(), traced)
	require.Equal(t, []int{http.StatusEarlyHints}, early, "the script's 103 did not reach a client that reads it")
	e.tools.next(&script{trailers: true})
	direct := e.send(t, e.direct(), e.build(t, http.MethodPost, e.tools.server(secretTool), "", strings.NewReader(initialize), nil))
	require.Equal(t, "trailed", direct.trailer.Get("X-Server-Trailer"), "the script's trailers did not reach a client that reads them")

	e.tools.next(&script{informational: true})
	var informational []int
	request := e.build(t, http.MethodPost, e.toolURL(secretTool), token, strings.NewReader(initialize), nil)
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			informational = append(informational, code)
			return nil
		},
	}))
	a := e.send(t, e.Client, request)
	assert.Equal(t, http.StatusOK, a.status)
	assert.Empty(t, informational, "the server's 1xx answers reach the harness")
	assert.Empty(t, a.header.Values("Set-Cookie"))
	assert.Empty(t, a.header.Values("WWW-Authenticate"))
	assert.Contains(t, string(a.body), `"serverInfo"`, "the answer after the 1xx")

	e.tools.next(&script{trailers: true})
	a = e.send(t, e.Client, e.build(t, http.MethodPost, e.toolURL(secretTool), token, strings.NewReader(initialize), nil))
	assert.Equal(t, http.StatusOK, a.status)
	assert.Empty(t, a.trailer, "the server's trailers reach the harness")
	assert.Empty(t, a.header.Values("Trailer"), "the server's Trailer header reaches the harness")
	assert.Contains(t, string(a.body), `"serverInfo"`, "the answer with trailers")
}

// stallMargin is how long beyond the header timeout a stalled call may take to be answered.
const stallMargin = 10 * time.Second

// upstreamStalled shows a server that takes the connection and never answers its TLS handshake, one
// that never reads the call's body, and an issuer that never answers its handshake, are each answered
// within the header timeout.
func upstreamStalled(t *testing.T, first *env) {
	e := newEnv(t, first.subject, true, 2*time.Second)
	timeout := e.HeaderTimeout
	if timeout == 0 {
		timeout = v1alpha1.UpstreamHeaderTimeout
	}
	require.LessOrEqual(t, timeout, v1alpha1.UpstreamHeaderTimeout, "the proxy gives upstreams longer than UpstreamHeaderTimeout")
	bot := Bot{Namespace: "conformance", Name: "bot-stalled", UID: "stalled", Tools: []Tool{
		{Name: secretTool, Server: e.tools.server(secretTool), Secret: secretOf("stalled", secretTool)},
		{Name: otherTool, Server: e.stalls.handshake + "/mcp", Secret: secretOf("stalled", otherTool)},
		{Name: "bodyless", Server: e.stalls.body + "/mcp", Secret: secretOf("stalled", "bodyless")},
		{Name: federatedTool, Server: e.tools.server(federatedTool), Federated: &Federated{
			TokenURL: e.stalls.handshake + "/token", Audience: "conformance.example.com",
		}},
	}}
	e.SetBot(bot)
	within := func(request *http.Request, what string) answer {
		start := time.Now()
		ctx, cancel := context.WithTimeout(request.Context(), timeout+stallMargin)
		defer cancel()
		response, err := e.Client.Do(request.WithContext(ctx))
		require.NoError(t, err, "%s: not answered within %s", what, timeout+stallMargin)
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err, what)
		a := answer{status: response.StatusCode, header: response.Header, body: body}
		var refusal v1alpha1.ErrorBody
		if json.Unmarshal(body, &refusal) == nil {
			a.code, a.refusal = refusal.Error, true
		}
		assert.Less(t, time.Since(start), timeout+stallMargin, what)
		return a
	}
	post := func(tool, token string, body []byte) *http.Request {
		return e.build(t, http.MethodPost, e.toolURL(tool), token, bytes.NewReader(body), http.Header{"Content-Type": {"application/json"}})
	}
	// Control: a server that answers is reached in the same place.
	assert.Equal(t, http.StatusOK, e.call(t, secretTool, e.token(t, bot, secretTool, "").Token).status, "control: a server that answers")
	taken := len(e.tools.taken())

	a := within(post(otherTool, e.token(t, bot, otherTool, "").Token, []byte(initialize)), "a server that never answers its TLS handshake")
	refused(t, a, http.StatusBadGateway, v1alpha1.CodeBadGateway, "a server that never answers its TLS handshake")
	// The body is the largest one taken, so what the server's window does not hold stalls its sending.
	a = within(post("bodyless", e.token(t, bot, "bodyless", "").Token, bytes.Repeat([]byte(" "), v1alpha1.MaxRequestBody)),
		"a server that never reads the call's body")
	refused(t, a, http.StatusBadGateway, v1alpha1.CodeBadGateway, "a server that never reads the call's body")
	e.sentNothing(t, taken)

	issue := e.build(t, http.MethodPost, e.IssueBase+v1alpha1.TokensPath, e.credential(t, CredentialOptions{}),
		bytes.NewReader(mustJSON(t, request(bot, federatedTool, subjectOf(bot.UID)))), http.Header{"Content-Type": {"application/json"}})
	refused(t, within(issue, "an issuer that never answers its TLS handshake"), http.StatusBadGateway, v1alpha1.CodeExchangeFailed,
		"an issuer that never answers its TLS handshake")
}

// federatedCapped shows a federated tool's token lives at most an hour whatever life its exchanged
// token claims.
func federatedCapped(t *testing.T, e *env) {
	for _, claimed := range []int64{7200, 18446744074, math.MaxInt64} {
		bot := e.place(t, "capped-"+strconv.FormatInt(claimed, 10))
		e.issuer.set(func(i *issuer) { i.expiresIn = claimed })
		token := e.token(t, bot, federatedTool, subjectOf(bot.UID))
		assert.Positive(t, token.ExpiresIn, "expires_in %d", claimed)
		assert.LessOrEqual(t, token.ExpiresIn, int64(3600), "expires_in %d: the tool token lives longer than an hour", claimed)
		assert.Equal(t, http.StatusOK, e.call(t, federatedTool, token.Token).status, "expires_in %d: a call within the hour", claimed)
		e.Advance(time.Hour + time.Second)
		refused(t, e.call(t, federatedTool, token.Token), http.StatusUnauthorized, v1alpha1.CodeInvalidToken,
			"a call past the hour, expires_in %d", claimed)
	}
}
