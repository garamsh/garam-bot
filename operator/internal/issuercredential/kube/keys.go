package kube

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/go-jose/go-jose/v4"
	"k8s.io/client-go/kubernetes"

	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
)

// The API server's ServiceAccount issuer discovery, which every ServiceAccount may read through the
// default system:service-account-issuer-discovery binding.
const (
	discoveryPath = "/.well-known/openid-configuration"
	keysPath      = "/openid/v1/jwks"
)

// Keys reads the API server's ServiceAccount issuer and its keys.
type Keys struct {
	Kube kubernetes.Interface
}

var _ issuercredential.Keys = Keys{}

func (k Keys) Keys(ctx context.Context) (issuercredential.Issuer, error) {
	rest := k.Kube.Discovery().RESTClient()
	read, err := rest.Get().AbsPath(discoveryPath).DoRaw(ctx)
	if err != nil {
		return issuercredential.Issuer{}, fmt.Errorf("read %s: %w", discoveryPath, err)
	}
	var discovery struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(read, &discovery); err != nil || discovery.Issuer == "" {
		return issuercredential.Issuer{}, fmt.Errorf("%s names no issuer", discoveryPath)
	}
	read, err = rest.Get().AbsPath(keysPath).DoRaw(ctx)
	if err != nil {
		return issuercredential.Issuer{}, fmt.Errorf("read %s: %w", keysPath, err)
	}
	var keys jose.JSONWebKeySet
	if err := json.Unmarshal(read, &keys); err != nil {
		return issuercredential.Issuer{}, fmt.Errorf("%s is no key set: %w", keysPath, err)
	}
	return issuercredential.Issuer{URL: discovery.Issuer, Keys: keys}, nil
}
