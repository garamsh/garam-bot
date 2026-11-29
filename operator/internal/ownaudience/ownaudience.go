// Package ownaudience names the audiences a service of the place's own accepts, for which the place
// issues no Bot's subject and holds a federated tool unavailable (interface 7's TOK-1, operator ADR 0103
// decision 3, ADR 0106). The connector and the manager both read it, so the two refuse one set.
package ownaudience

import (
	"slices"

	modelgateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// Of are the audiences the place's own services accept, but the API server's ServiceAccount issuer,
// which is read live: workspace, interface 7's; botToken, interface 6's; interface 5's and interface
// 8's; and api, every other audience the API server accepts.
func Of(workspace, botToken string, api []string) []string {
	return append([]string{workspace, botToken, modelgateway.Audience, interface8.Audience}, api...)
}

// Holds reports whether audience is one of own, or issuer, the API server's ServiceAccount issuer,
// which its --api-audiences default to.
func Holds(own []string, issuer, audience string) bool {
	return audience == issuer || slices.Contains(own, audience)
}
