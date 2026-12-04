package bottoken_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/bottoken"
)

func TestBotGRN_NamesTheBotInTheOrganizationOfARecordOfAnyType(t *testing.T) {
	for name, record := range map[string]string{
		"garam's instance record": "grn:acme/iam/instance/i-1",
		"a cluster record":        "grn:acme/iam/cluster/c-1",
	} {
		t.Run(name, func(t *testing.T) {
			grn, err := bottoken.BotGRN(record, "decl-mira")

			require.NoError(t, err)
			assert.Equal(t, bottoken.GRN("grn:acme/iam/bot/decl-mira"), grn)
		})
	}
}

func TestBotGRN_RefusesARecordThatNamesNoOrganizationOfIAM(t *testing.T) {
	for name, record := range map[string]string{
		"no organization": "grn:/iam/instance/i-1",
		"another service": "grn:acme/platform/instance/i-1",
		"not a GRN":       "acme/iam/instance/i-1",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := bottoken.BotGRN(record, "decl-mira")

			assert.Error(t, err)
		})
	}
}
