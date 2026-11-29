package v1alpha1_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"

	v1alpha1 "github.com/garamsh/garam-bot/api/bot-token/v1alpha1"
)

func TestOpenAPI_MatchesTheGoTypes(t *testing.T) {
	c := openapicheck.Load(t, "openapi.yaml")
	c.Struct("Token", v1alpha1.Token{})
	c.Struct("ErrorBody", v1alpha1.ErrorBody{})
	c.Enum("Code", string(v1alpha1.CodeUseDPoPNonce), string(v1alpha1.CodeInvalidDPoPProof), string(v1alpha1.CodeInvalidCredential),
		string(v1alpha1.CodeUnknownBot), string(v1alpha1.CodeRefused), string(v1alpha1.CodeTemporarilyUnavailable))
	c.Operations("POST " + v1alpha1.TokenPath)
	c.Done()
}
