// Package issuercredential checks the credential an issuer presents to a service the chart runs: the
// issuer's projected ServiceAccount token of the service's own audience, verified against the API
// server's keys and bound to a live Pod of the issuer. The model gateway and the tool proxy both check
// their issue surface's credentials with it.
package issuercredential
