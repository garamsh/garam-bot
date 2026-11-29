package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

const (
	// maxCredentialLife bounds a credential's life (CRED-2), and so how long a replaced key stays in
	// the JWKS (CRED-1).
	maxCredentialLife = time.Hour
	// keyLife is how long a signing key signs before it is replaced (CRED-3).
	keyLife = 24 * time.Hour
)

// signingKey is one key of the place's credentials, made in memory and never written (CRED-3).
type signingKey struct {
	key  *ecdsa.PrivateKey
	kid  string
	made time.Time
	// replaced is when a newer key took its place; zero for the key that signs.
	replaced time.Time
}

func newSigningKey(now time.Time) (*signingKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make a signing key: %w", err)
	}
	return &signingKey{key: key, kid: randomHex(8), made: now}, nil
}

// rotateKeysLocked replaces the signing key once it is keyLife old, and drops a replaced key once no
// credential it signed can still be within its life. s.mu is held.
func (s *service) rotateKeysLocked() {
	now := s.opts.Now()
	if current := s.keys[len(s.keys)-1]; now.Sub(current.made) >= keyLife {
		key, err := newSigningKey(now)
		if err != nil {
			s.log.Error("replace the place's signing key", "error", err)
		} else {
			current.replaced = now
			s.keys = append(s.keys, key)
		}
	}
	kept := s.keys[:0]
	for _, k := range s.keys {
		if k.replaced.IsZero() || now.Sub(k.replaced) <= maxCredentialLife {
			kept = append(kept, k)
		}
	}
	s.keys = kept
}

func (s *service) JWKS() jose.JSONWebKeySet {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotateKeysLocked()
	set := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{}}
	for _, k := range s.keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.key.PublicKey, KeyID: k.kid, Algorithm: string(jose.ES256), Use: "sig"})
	}
	return set
}

func (s *service) Credential(audience string, life time.Duration) (string, error) {
	if audience == "" || life <= 0 || life > maxCredentialLife {
		return "", errors.New("a credential has one audience and lives at most an hour")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.host.Instance == "" {
		return "", ErrNoHost
	}
	s.rotateKeysLocked()
	current := s.keys[len(s.keys)-1]
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: current.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), current.kid))
	if err != nil {
		return "", err
	}
	now := s.opts.Now()
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: v1alpha1.IssuerPrefix + s.placeID, Subject: s.host.Instance, Audience: jwt.Audience{audience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(life)), ID: randomHex(16),
	}).Serialize()
}
