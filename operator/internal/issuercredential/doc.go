// Package issuercredential checks the credential an issuer presents to a service the chart runs: the
// issuer's projected ServiceAccount token of the service's own audience, verified against the API
// server's keys and bound to a live Pod of the issuer. The model gateway checks its issue surface's
// credentials with it. The tool proxy's are checked by pkg/toolproxy, which reads the same keys and Pods
// through its Keys and Pods ports.
package issuercredential
