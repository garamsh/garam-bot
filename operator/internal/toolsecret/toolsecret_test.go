package toolsecret_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

var bot = toolsecret.Bot{Namespace: "team-a", Name: "reviewer", UID: "0b1c2d3e-aaaa-bbbb-cccc-000000000001", Tools: []toolsecret.Tool{
	{Name: "github", Server: "https://mcp.example.com/mcp", Mode: toolsecret.ModeSecretRef},
	{Name: "deploy", Server: "https://deploy.example.com/mcp", Mode: toolsecret.ModeFederated,
		TokenURL: "https://sts.example.com/token", Audience: "deploy.example.com", Scope: "deploy"},
}}

func TestEncode_IsReadBackByDecode(t *testing.T) {
	data, err := toolsecret.Encode(bot, map[string]string{"github": "ghp-token"})
	require.NoError(t, err)
	read, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, bot, read)
	assert.Equal(t, map[string]string{"github": "ghp-token"}, credentials)
}

func TestEncode_RefusesASecretRefToolWithNoCredentialAndACredentialOfNoSuchTool(t *testing.T) {
	_, err := toolsecret.Encode(bot, map[string]string{})
	assert.Error(t, err, "a secretRef tool with no credential")
	_, err = toolsecret.Encode(bot, map[string]string{"github": "ghp-token", "deploy": "stray"})
	assert.Error(t, err, "a credential of a tool that is not secretRef")
	_, err = toolsecret.Encode(bot, map[string]string{"github": "ghp-token"})
	assert.NoError(t, err, "control: each secretRef tool's credential, and no other")
}

func TestDecode_RefusesWhatIsNotOfItsForm(t *testing.T) {
	good, err := toolsecret.Encode(bot, map[string]string{"github": "ghp-token"})
	require.NoError(t, err)
	for name, data := range map[string]map[string][]byte{
		"no bot":                  {"credential-github": []byte("ghp-token")},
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
	data, err := toolsecret.Encode(bot, map[string]string{"github": "ghp-token"})
	require.NoError(t, err)
	data["credential-deploy"] = []byte("stray")
	data["credential-absent"] = []byte("stray")
	_, credentials, err := toolsecret.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github": "ghp-token"}, credentials)
}

func TestName_IsTheBotsUIDBehindAPrefixOrNoneForAUIDNoNameCanCarry(t *testing.T) {
	assert.Equal(t, "garam-tools-"+bot.UID, toolsecret.Name(bot.UID))
	for _, uid := range []string{"", "A", "a/b", "-a", "a."} {
		assert.Empty(t, toolsecret.Name(uid), uid)
	}
}
