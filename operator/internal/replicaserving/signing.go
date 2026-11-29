package replicaserving

import (
	"context"
	"crypto/ecdsa"
)

// SigningKeys holds the key a service signs its tokens with. Every replica, and the service after a
// restart, loads the same key, so a token one issued is taken by each of them.
type SigningKeys interface {
	Load(ctx context.Context) (*ecdsa.PrivateKey, error)
}
