package controller

import "testing"

func TestBotGRN_RefusesARecordThatNamesNoOrganizationOfIAM(t *testing.T) {
	for _, record := range []string{"", "grn:acme", "arn:acme/iam/cluster/c1", "grn:/iam/cluster/c1", "grn:acme/bot/cluster/c1"} {
		if grn, err := botGRN(record, "decl-mira"); err == nil {
			t.Errorf("botGRN(%q) = %q, want a refusal", record, grn)
		}
	}
}
