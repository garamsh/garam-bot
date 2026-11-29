package v1alpha1_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

func TestParseTokenRequest_TakesOneObjectOfItsMembers(t *testing.T) {
	request, err := v1alpha1.ParseTokenRequest([]byte(` {"tool":"t","uid":"u", "namespace":"ns","name":"bot","subject":"s"}` + "\n"))
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.TokenRequest{Namespace: "ns", Name: "bot", UID: "u", Tool: "t", Subject: "s"}, request)
}

func TestParseTokenRequest_RefusesWhatT3Refuses(t *testing.T) {
	for name, body := range map[string]string{
		"an unknown member": `{"namespace":"ns","name":"bot","uid":"u","tool":"t","scope":"x"}`,
		"another case":      `{"Namespace":"ns","name":"bot","uid":"u","tool":"t"}`,
		"a member twice":    `{"namespace":"ns","name":"bot","uid":"u","tool":"t","tool":"other"}`,
		"trailing data":     `{"namespace":"ns","name":"bot","uid":"u","tool":"t"}x`,
		"two objects":       `{"namespace":"ns","name":"bot","uid":"u","tool":"t"}{}`,
		"not a string":      `{"namespace":"ns","name":"bot","uid":"u","tool":1}`,
		"an array":          `[{"namespace":"ns","name":"bot","uid":"u","tool":"t"}]`,
		"cut short":         `{"namespace":"ns","name":"bot"`,
		"empty":             ``,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := v1alpha1.ParseTokenRequest([]byte(body))
			assert.Error(t, err)
		})
	}
}

func TestTokenRequestCheck_RefusesAMissingMemberAndWhatIsAboveItsBound(t *testing.T) {
	whole := v1alpha1.TokenRequest{Namespace: "ns", Name: "bot", UID: "u", Tool: "t"}
	require.NoError(t, whole.Check(), "control: every member given")
	withSubject := whole
	withSubject.Subject = strings.Repeat("s", v1alpha1.MaxSubjectBytes)
	require.NoError(t, withSubject.Check(), "control: a subject of MaxSubjectBytes")
	long := strings.Repeat("n", v1alpha1.MaxIdentity+1)
	for name, change := range map[string]func(r *v1alpha1.TokenRequest){
		"no namespace":           func(r *v1alpha1.TokenRequest) { r.Namespace = "" },
		"no name":                func(r *v1alpha1.TokenRequest) { r.Name = "" },
		"no uid":                 func(r *v1alpha1.TokenRequest) { r.UID = "" },
		"no tool":                func(r *v1alpha1.TokenRequest) { r.Tool = "" },
		"a uid above its bound":  func(r *v1alpha1.TokenRequest) { r.UID = long },
		"a tool above its bound": func(r *v1alpha1.TokenRequest) { r.Tool = long },
		"a subject above 16 KiB": func(r *v1alpha1.TokenRequest) { r.Subject = strings.Repeat("s", v1alpha1.MaxSubjectBytes+1) },
	} {
		r := whole
		change(&r)
		assert.Error(t, r.Check(), name)
	}
}

func TestIsToolName_TakesInterface1sNamesAlone(t *testing.T) {
	for _, name := range []string{"github", "a", "web-search", "s3", strings.Repeat("a", v1alpha1.MaxToolName)} {
		assert.True(t, v1alpha1.IsToolName(name), name)
	}
	for _, name := range []string{"", "GitHub", "-github", "github-", "git_hub", "git/hub", "%67ithub", ".", "..",
		strings.Repeat("a", v1alpha1.MaxToolName+1)} {
		assert.False(t, v1alpha1.IsToolName(name), name)
	}
}

func TestCheckToolURL_RefusesWhatDECL2HoldsUnavailable(t *testing.T) {
	for _, raw := range []string{"https://mcp.example.com/mcp", "https://localhost:8443/mcp"} {
		assert.NoError(t, v1alpha1.CheckToolURL(raw), raw)
	}
	for _, raw := range []string{
		"http://mcp.example.com/mcp", "https://10.0.0.7/mcp", "https://[::1]:8443/mcp", "https://169.254.169.254/",
		"mcp.example.com/mcp", "https://", "://bad",
	} {
		assert.Error(t, v1alpha1.CheckToolURL(raw), raw)
	}
}

func TestBearerToken_TakesTheSchemeInAnyCase(t *testing.T) {
	for value, want := range map[string]string{
		"Bearer abc": "abc", "bearer abc": "abc", "BEARER abc": "abc",
		"Basic abc": "", "Bearer": "", "": "", "Bearerabc": "",
	} {
		assert.Equal(t, want, v1alpha1.BearerToken(value), "%q", value)
	}
}
