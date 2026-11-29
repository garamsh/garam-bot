package v1alpha1_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"

	v1alpha1 "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
)

func TestOpenAPI_MatchesTheGoTypes(t *testing.T) {
	c := openapicheck.Load(t, "openapi.yaml")
	c.Struct("TokenRequest", v1alpha1.TokenRequest{})
	c.Struct("ModelToken", v1alpha1.ModelToken{})
	c.Struct("ErrorBody", v1alpha1.ErrorBody{})
	c.Struct("ProviderError", v1alpha1.ProviderError{})
	c.Struct("ProviderDetail", v1alpha1.ProviderDetail{})
	c.Enum("Code", string(v1alpha1.CodeInvalid), string(v1alpha1.CodeInvalidCredential), string(v1alpha1.CodeForbidden),
		string(v1alpha1.CodeNotFound), string(v1alpha1.CodeTemporarilyUnavailable))
	c.Operations(
		"POST "+v1alpha1.TokensPath,
		"POST "+v1alpha1.MessagesPath,
		"POST "+v1alpha1.CountTokensPath,
	)
	c.Done()
}
