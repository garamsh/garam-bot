package v1alpha1_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"

	v1alpha1 "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

func TestOpenAPI_MatchesTheGoTypes(t *testing.T) {
	c := openapicheck.Load(t, "openapi.yaml")
	c.Struct("Workspace", v1alpha1.Workspace{})
	c.Struct("Model", v1alpha1.Model{})
	c.Struct("Tool", v1alpha1.Tool{})
	c.Struct("Federated", v1alpha1.Federated{})
	c.Struct("Files", v1alpha1.Files{})
	c.Struct("File", v1alpha1.File{})
	c.Struct("TokensRequest", v1alpha1.TokensRequest{})
	c.Struct("SessionTokens", v1alpha1.SessionTokens{})
	c.Struct("Token", v1alpha1.Token{})
	c.Struct("ErrorBody", v1alpha1.ErrorBody{})
	c.Enum("Phase", string(workspace.PhasePending), string(workspace.PhaseRunning), string(workspace.PhaseStopping),
		string(workspace.PhaseStopped), string(workspace.PhaseFailed), string(workspace.PhaseUnknown))
	var codes []string
	for _, code := range v1alpha1.Codes {
		codes = append(codes, string(code))
	}
	c.Enum("Code", codes...)
	one := v1alpha1.WorkspacesPath + "{attachment}"
	c.Operations(
		"PUT "+one,
		"GET "+one,
		"PUT "+one+v1alpha1.FilesSuffix,
		"GET "+one+v1alpha1.DialSuffix,
		"POST "+one+v1alpha1.TokensSuffix,
	)
	c.Done()
}
