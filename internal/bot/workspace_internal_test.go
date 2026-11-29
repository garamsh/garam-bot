package bot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

func TestReadSubject_TrimsItReadsNoneOfAnAbsentFileAndRefusesOneOverTOK1sBound(t *testing.T) {
	dir := t.TempDir()
	trimmed := filepath.Join(dir, "docs")
	require.NoError(t, os.WriteFile(trimmed, []byte(" subject-of-docs\n"), 0o600))
	subject, err := readSubject(trimmed)
	require.NoError(t, err)
	assert.Equal(t, "subject-of-docs", subject)

	subject, err = readSubject(filepath.Join(dir, "absent"))
	require.NoError(t, err, "an absent file is no subject")
	assert.Empty(t, subject)

	long := filepath.Join(dir, "long")
	over := strings.Repeat("s", access.MaxSubjectBytes+1)
	require.NoError(t, os.WriteFile(long, []byte(over), 0o600))
	_, err = readSubject(long)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "sss", "no subject reaches an error")
	// Control: one at the bound is read.
	require.NoError(t, os.WriteFile(long, []byte(over[1:]), 0o600))
	_, err = readSubject(long)
	assert.NoError(t, err)
}
