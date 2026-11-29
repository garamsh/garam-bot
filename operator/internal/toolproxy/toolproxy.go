// Package toolproxy is interface 8 served at a cluster (operator ADR 0101): pkg/toolproxy over the
// cluster's own place. Its issuer is the connector, checked as issuercredential checks a projected
// ServiceAccount token, and its Bots and their credentials are the tool Secrets the manager writes into
// the proxy's namespace, which the kube sub-package reads.
package toolproxy

import (
	"context"
	"errors"
	"fmt"

	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
)

// Credentials checks a projected ServiceAccount token, as issuercredential.Verifier does.
type Credentials interface {
	Verify(ctx context.Context, raw string) (issuercredential.Verified, error)
	CheckPod(ctx context.Context, verified issuercredential.Verified) error
}

// Issuers is pkg/toolproxy's Issuers over the connector's projected ServiceAccount token (ISS-1).
type Issuers struct {
	Credentials Credentials
	// Issuer is the one ServiceAccount, as <namespace>/<name>, the proxy serves: the connector's.
	Issuer string
}

var _ proxy.Issuers = Issuers{}

// Verify answers the ServiceAccount the credential names. Its Pod is read only where that is the
// issuer the proxy serves, whose namespace is the one the proxy may read Pods in, so another
// ServiceAccount's credential is answered by its name, and the proxy refuses it as an issuer it does not
// serve (ISS-3).
func (i Issuers) Verify(ctx context.Context, credential string) (string, error) {
	verified, err := i.Credentials.Verify(ctx, credential)
	if err == nil && verified.Issuer == i.Issuer {
		err = i.Credentials.CheckPod(ctx, verified)
	}
	switch {
	case errors.Is(err, issuercredential.ErrCredential):
		return "", fmt.Errorf("%w: %w", proxy.ErrCredential, err)
	case err != nil:
		return "", err
	}
	return verified.Issuer, nil
}
