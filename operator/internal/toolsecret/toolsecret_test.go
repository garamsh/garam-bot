package toolsecret_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

// The test's tools and credential.
const (
	githubTool  = "github"
	deployTool  = "deploy"
	githubToken = "ghp-token"
)

var bot = toolsecret.Bot{Namespace: "team-a", Name: "reviewer", UID: "0b1c2d3e-aaaa-bbbb-cccc-000000000001", Tools: []toolsecret.Tool{
	{Name: githubTool, Server: "https://mcp.example.com/mcp", Mode: toolsecret.ModeSecretRef},
	{Name: deployTool, Server: "https://deploy.example.com/mcp", Mode: toolsecret.ModeFederated,
		TokenURL: "https://sts.example.com/token", Audience: "deploy.example.com", Scope: deployTool},
}}

func TestEncode_IsReadBackByDecode(t *testing.T) {
	data, err := toolsecret.Encode(bot, map[string]string{githubTool: githubToken})
	require.NoError(t, err)
	read, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, bot, read)
	assert.Equal(t, map[string]string{githubTool: githubToken}, credentials)
}

func TestEncode_RefusesACredentialOfNoSecretRefToolOrAnEmptyOne(t *testing.T) {
	_, err := toolsecret.Encode(bot, map[string]string{githubTool: ""})
	assert.Error(t, err, "an empty credential")
	_, err = toolsecret.Encode(bot, map[string]string{githubTool: githubToken, deployTool: "stray"})
	assert.Error(t, err, "a credential of a tool that is not secretRef")
	_, err = toolsecret.Encode(bot, map[string]string{githubTool: githubToken})
	assert.NoError(t, err, "control: each secretRef tool's credential, and no other")
}

func TestDecode_RefusesWhatIsNotOfItsForm(t *testing.T) {
	good, err := toolsecret.Encode(bot, map[string]string{githubTool: githubToken})
	require.NoError(t, err)
	for name, data := range map[string]map[string][]byte{
		"no bot":                  {"credential-github": []byte(githubToken)},
		"not JSON":                {toolsecret.DataBot: []byte("{")},
		"an unknown field":        {toolsecret.DataBot: []byte(`{"namespace":"a","name":"b","uid":"c","tools":[],"extra":1}`)},
		"no namespace":            {toolsecret.DataBot: []byte(`{"name":"b","uid":"c","tools":[]}`)},
		"a uid no name can carry": {toolsecret.DataBot: []byte(`{"namespace":"a","name":"b","uid":"C/../d","tools":[]}`)},
	} {
		_, _, err := toolsecret.Decode(data)
		assert.ErrorIs(t, err, toolsecret.ErrForm, name)
	}
	_, _, err = toolsecret.Decode(good)
	assert.NoError(t, err, "control: an encoded Secret")
}

func TestDecode_AnswersNoCredentialItsToolsDoNotName(t *testing.T) {
	data, err := toolsecret.Encode(bot, map[string]string{githubTool: githubToken})
	require.NoError(t, err)
	data["credential-deploy"] = []byte("stray")
	data["credential-absent"] = []byte("stray")
	_, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{githubTool: githubToken}, credentials)
}

func TestName_IsTheBotsUIDBehindAPrefixOrNoneForAUIDNoNameCanCarry(t *testing.T) {
	assert.Equal(t, "garam-tools-"+bot.UID, toolsecret.Name(bot.UID))
	for _, uid := range []string{"", "A", "a/b", "-a", "a."} {
		assert.Empty(t, toolsecret.Name(uid), uid)
	}
}

func TestEncode_WritesASecretRefToolWithNoCredentialAsNone(t *testing.T) {
	data, err := toolsecret.Encode(bot, map[string]string{})
	require.NoError(t, err)
	read, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, bot, read, "the tool is still the Bot's")
	assert.Empty(t, credentials, "with no credential, so its calls are answered 503")
}

func TestDecode_AnswersACredentialTrimmedAndNoneOfWhiteSpaceAlone(t *testing.T) {
	data, err := toolsecret.Encode(bot, map[string]string{githubTool: githubToken})
	require.NoError(t, err)
	data["credential-github"] = []byte(" " + githubToken + "\n")
	_, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{githubTool: githubToken}, credentials, "a credential copied with its line's end")
	data["credential-github"] = []byte(" \n")
	_, credentials, err = toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Empty(t, credentials, "a credential of white space alone is none, so the tool's calls are answered 503")
}
