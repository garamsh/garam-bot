package conformance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

var cases = []testCase{
	{"T-2/each surface answers the other's paths and any other 404, and sends nothing on", surfacesApart},
	{"T-3/a body naming a member it does not know, one twice, or more than one object is refused", bodyRefused},
	{"T-4/the Bearer scheme is taken in any case", bearerAnyCase},
	{"ISS-1/an issuer's credential that is missing, foreign, altered, expired, of another audience or past an hour is refused", credentialRefused},
	{"ISS-1/a credential naming no issuer the proxy serves is forbidden", issuerForbidden},
	{"ISS-2/a request missing a member or above its bounds is refused", requestBounds},
	{"ISS-2/a bot the place does not hold, one made again, or a tool it does not declare is unknown", unknownTool},
	{"ISS-2/a garam tool is unsupported", garamUnsupported},
	{"ISS-2/a subject for a tool that is not federated, or none for one that is, is refused", subjectRules},
	{"ISS-3/the issue surface refuses its path and method, then the credential, then the issuer, then the body", issueOrder},
	{"TOKEN-1/a token lives at most an hour and is refused once it expires", tokenLife},
	{"TOKEN-2/a secretRef tool's token issued before a restart is taken after it", tokenAcrossRestart},
	{"FED-1/a federated tool's subject is exchanged as RFC 8693 states, and the exchanged token is the tool's credential", federatedExchange},
	{"FED-1/an exchange refused, redirected or unreachable is answered exchange_failed and issues nothing", exchangeFailed},
	{"FED-1/a federated tool's token expires no later than its exchanged token", federatedLife},
	{"FED-2/a federated tool whose exchanged token is lost is answered 503 and sent nowhere until it is issued again", federatedLost},
	{"CALL-1/a path below a tool, a path of no tool and another method are refused and sent nowhere", callPath},
	{"CALL-2/a call with no token, one not issued, one altered or one expired is refused with a Bearer challenge", callTokenRefused},
	{"CALL-2/a token of another tool, or of a bot or tool the place no longer holds, is forbidden", callForbidden},
	{"CALL-3/a call is forwarded with its method and body, no header but MCP's own, the tool's credential and the transport's", callForwarded},
	{"CALL-3/the server's answer is passed on with its status and headers, its cookies dropped", answerPassed},
	{"CALL-3/a streamed answer is passed on as each part arrives", streamPassed},
	{"CALL-3/a secretRef credential the place changes is the one sent next, and one it removes is answered 503", secretChanged},
	{"CALL-4/a server's redirect is answered 502 and no call reaches its Location, nor does a hang-up", redirectRefused},
	{"CALL-5/a body above 4 MiB is refused and sent nowhere, and one of 4 MiB is forwarded", bodySize},
	{"CALL-6/a server that hangs up in the middle of a stream breaks the answer off", streamBroken},
	{"CALL-7/the tool surface refuses the path and method, then the token, then the tool", callOrder},
	{"LIMIT-1/a bot past its limit is answered 429 alone, and sent nowhere", limitBot},
	{"LIMIT-2/an issuer past its limit is answered 429", limitIssuer},
	{"SEC-1/no answer of the proxy's own carries a credential, a token or a subject", secretsNotAnswered},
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
		"missing":             "",
		"foreign":             e.credential(t, CredentialOptions{Foreign: true}),
		"altered":             alter(good),
		"expired":             e.credential(t, CredentialOptions{Expired: true}),
		"of another audience": e.credential(t, CredentialOptions{Audience: "garam-model-gateway"}),
		"past an hour":        e.credential(t, CredentialOptions{Life: v1alpha1.MaxTokenLife + time.Minute}),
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
	e.place(t, "order")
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
		TokenURL: "https://127.0.0.1:1/token", Audience: "conformance.example.com",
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
		assert.Equal(t, http.StatusMethodNotAllowed, a.status, method)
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
	unreachable.Tools = []Tool{{Name: secretTool, Server: "https://127.0.0.1:1/mcp", Secret: secretOf(bot.UID, secretTool)}}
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
	assert.NotEmpty(t, a.header.Get(v1alpha1.HeaderRetryAfter))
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
	assert.NotEmpty(t, a.header.Get(v1alpha1.HeaderRetryAfter))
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
