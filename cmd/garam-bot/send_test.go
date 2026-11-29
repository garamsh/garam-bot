package main_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	garambot "github.com/garamsh/garam-bot/cmd/garam-bot"
)

func TestSendCommand_WritesStdinToTheInboxUnderTheTaskIdentifier(t *testing.T) {
	dir := t.TempDir()
	root := garambot.NewRootCommand()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetIn(strings.NewReader("write the release notes"))
	root.SetArgs([]string{"send", "--inbox-dir", dir, "task-1"})

	require.NoError(t, root.Execute())

	written, err := os.ReadFile(filepath.Join(dir, "task-1"))
	require.NoError(t, err)
	assert.Equal(t, "write the release notes", string(written))
}

func TestSendCommand_RefusesAnIdentifierNoTaskHas(t *testing.T) {
	root := garambot.NewRootCommand()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetIn(strings.NewReader("x"))
	root.SetArgs([]string{"send", "--inbox-dir", t.TempDir(), ".hidden"})

	assert.Error(t, root.Execute())
}

func TestStatusCommand_PrintsTheStatusFileAsItIsHeld(t *testing.T) {
	file := filepath.Join(t.TempDir(), "status.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"state":"Running","session":{"completed":1}}`), 0o600))
	root := garambot.NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"status", "--status-file", file})

	require.NoError(t, root.Execute())

	assert.JSONEq(t, `{"state":"Running","session":{"completed":1}}`, out.String())
}

func TestStatusCommand_FailsWhereRunWroteNoStatus(t *testing.T) {
	root := garambot.NewRootCommand()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"status", "--status-file", filepath.Join(t.TempDir(), "absent.json")})

	assert.ErrorContains(t, root.Execute(), "read the status")
}
