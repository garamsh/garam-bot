package toolcatalog_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/toolcatalog"
)

var catalog = toolcatalog.Catalog{
	Namespace: "team-a", Name: "reviewer", UID: "0b1c2d3e-aaaa-bbbb-cccc-000000000001",
	Tools: []toolcatalog.Tool{
		{Name: "github", Mode: toolcatalog.ModeSecretRef},
		{Name: "deploy", Mode: toolcatalog.ModeFederated, Audience: "deploy.example.com"},
	},
}

func TestEncode_IsReadBackByDecode(t *testing.T) {
	data, err := toolcatalog.Encode(catalog)
	require.NoError(t, err)
	read, err := toolcatalog.Decode(data)
	require.NoError(t, err)
	assert.Equal(t, catalog, read)
}

func TestDecode_RefusesWhatIsNotOfItsForm(t *testing.T) {
	const bot = `"namespace":"a","name":"b","uid":"c"`
	for name, raw := range map[string]string{
		"no catalog":                       "",
		"not JSON":                         "{",
		"an unknown field":                 `{` + bot + `,"tools":[],"credential":"x"}`,
		"no namespace":                     `{"name":"b","uid":"c","tools":[]}`,
		"a uid no name can carry":          `{"namespace":"a","name":"b","uid":"C/../d","tools":[]}`,
		"a tool of no name":                `{` + bot + `,"tools":[{"mode":"secretRef"}]}`,
		"a tool twice":                     `{` + bot + `,"tools":[{"name":"t","mode":"secretRef"},{"name":"t","mode":"secretRef"}]}`,
		"a federated tool of no audience":  `{` + bot + `,"tools":[{"name":"t","mode":"federated"}]}`,
		"a secretRef tool of an audience":  `{` + bot + `,"tools":[{"name":"t","mode":"secretRef","audience":"x"}]}`,
		"a garam tool, held unavailable":   `{` + bot + `,"tools":[{"name":"t","mode":"garam"}]}`,
		"a tool of a mode no catalog name": `{` + bot + `,"tools":[{"name":"t","mode":"basic"}]}`,
	} {
		_, err := toolcatalog.Decode(map[string]string{toolcatalog.DataTools: raw})
		assert.ErrorIs(t, err, toolcatalog.ErrForm, name)
	}
	_, err := toolcatalog.Decode(map[string]string{toolcatalog.DataTools: `{` + bot + `,"tools":[]}`})
	assert.NoError(t, err, "control: a catalog of no tool")
}

func TestName_IsTheBotsUIDBehindAPrefixOrNoneForAUIDNoNameCanCarry(t *testing.T) {
	assert.Equal(t, "garam-tools-"+catalog.UID, toolcatalog.Name(catalog.UID))
	for _, uid := range []string{"", "A", "a/b", "-a", "a."} {
		assert.Empty(t, toolcatalog.Name(uid), uid)
	}
}
