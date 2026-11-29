package ownaudience_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/garamsh/garam-bot/operator/internal/ownaudience"
)

// apiAudience stands for an audience the API server accepts besides its URL.
const apiAudience = "api"

func TestOf_AreInterface7sInterface6sTheGatewaysTheProxysAndTheAPIServersOthers(t *testing.T) {
	assert.Equal(t, []string{
		"garam-workspace", "garam-connector", "garam-model-gateway", "garam-tool-proxy",
		"https://kubernetes.default.svc", apiAudience,
	}, ownaudience.Of("garam-workspace", "garam-connector", []string{"https://kubernetes.default.svc", apiAudience}))
}

func TestHolds_EachOwnAudienceAndTheIssuerAndNoOther(t *testing.T) {
	own := ownaudience.Of("garam-workspace", "garam-connector", []string{apiAudience})
	const issuer = "https://issuer.example"
	for _, audience := range append(own, issuer) {
		assert.True(t, ownaudience.Holds(own, issuer, audience), audience)
	}
	// The control: an audience of no service of the place's.
	assert.False(t, ownaudience.Holds(own, issuer, "https://tracker.example"))
	assert.False(t, ownaudience.Holds(own, issuer, ""))
}
