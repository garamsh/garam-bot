package v1alpha1_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

func TestOpenAPI_MatchesTheGoTypes(t *testing.T) {
	c := openapicheck.Load(t, "openapi.yaml")
	c.Struct("TokenRequest", v1alpha1.TokenRequest{})
	c.Struct("ToolToken", v1alpha1.ToolToken{})
	c.Struct("ExchangeAnswer", v1alpha1.ExchangeAnswer{})
	c.Struct("ErrorBody", v1alpha1.ErrorBody{})
	c.Enum("Code", string(v1alpha1.CodeInvalid), string(v1alpha1.CodeInvalidCredential), string(v1alpha1.CodeInvalidToken),
		string(v1alpha1.CodeForbidden), string(v1alpha1.CodeNotFound), string(v1alpha1.CodeUnknownTool), string(v1alpha1.CodeUnsupported),
		string(v1alpha1.CodeExchangeFailed), string(v1alpha1.CodeBadGateway), string(v1alpha1.CodeTooLarge), string(v1alpha1.CodeTemporarilyUnavailable))
	tool := v1alpha1.ToolsPath + "{tool}"
	c.Operations(
		"POST "+v1alpha1.TokensPath,
		"POST "+tool,
		"GET "+tool,
		"DELETE "+tool,
	)
	c.Done()
}
