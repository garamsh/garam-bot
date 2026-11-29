// Package toolproxy is interface 8 served at a cluster (operator ADR 0101): pkg/toolproxy over the
// cluster's own place. Its issuer is the connector, whose projected ServiceAccount token pkg/toolproxy
// verifies against the API server's keys and the Pod it is bound to, and its Bots and their credentials
// are the tool Secrets the manager writes into the proxy's namespace, which the kube sub-package reads.
package toolproxy

import (
	"context"
	"errors"

	"github.com/go-jose/go-jose/v4"

	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
)

// Keys is pkg/toolproxy's Keys over the API server's ServiceAccount token keys. pkg/toolproxy compares no
// credential's iss with the issuer: the keys come from this API server's discovery alone, so a
// credential that verifies under them is that server's. A discovery answer that names no issuer is
// refused, as it is no API server's.
type Keys struct {
	APIServer issuercredential.Keys
}

var _ proxy.Keys = Keys{}

func (k Keys) Keys(ctx context.Context) (jose.JSONWebKeySet, error) {
	issuer, err := k.APIServer.Keys(ctx)
	if err != nil {
		return jose.JSONWebKeySet{}, err
	}
	if issuer.URL == "" {
		return jose.JSONWebKeySet{}, errors.New("the API server's discovery names no issuer")
	}
	return issuer.Keys, nil
}

// Pods is pkg/toolproxy's Pods over the API server's Pods. pkg/toolproxy reads the Pod of the served
// issuer's credentials alone, so a Pod is answered live only where it is of that UID and runs as
// ServiceAccount, the issuer's own name: a credential bound to a Pod of another ServiceAccount of the
// namespace is refused.
type Pods struct {
	Pods           issuercredential.Pods
	ServiceAccount string
}

var _ proxy.Pods = Pods{}

func (p Pods) PodLive(ctx context.Context, namespace, name, uid string) (bool, error) {
	pod, live, err := p.Pods.Pod(ctx, namespace, name)
	if err != nil {
		return false, err
	}
	return live && pod.UID == uid && pod.ServiceAccount == p.ServiceAccount, nil
}
