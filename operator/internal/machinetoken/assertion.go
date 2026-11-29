package machinetoken

import (
	"crypto"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"io"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// assertionLifetime is exp - iat; garam refuses more than 60 seconds.
const assertionLifetime = 60 * time.Second

// jtiBytes is the random length of an assertion's jti: 256 bits, 43 base64url characters, inside
// garam's 22 to 128.
const jtiBytes = 32

// sign makes one assertion over id's key, naming the kid of that same key, a jti fresh from random,
// and iat at now.
func sign(id Signer, now time.Time, random io.Reader) (string, error) {
	kid, err := thumbprint(&id.Key.PublicKey)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, jtiBytes)
	if _, err := io.ReadFull(random, nonce); err != nil {
		return "", fmt.Errorf("draw an assertion's jti: %w", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: id.Key, KeyID: kid}},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		return "", fmt.Errorf("prepare the assertion's signer: %w", err)
	}
	issued := now.Truncate(time.Second)
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:   id.ClientID,
		Subject:  id.ClientID,
		Audience: jwt.Audience{id.TokenURL},
		IssuedAt: jwt.NewNumericDate(issued),
		Expiry:   jwt.NewNumericDate(issued.Add(assertionLifetime)),
		ID:       base64.RawURLEncoding.EncodeToString(nonce),
	}).Serialize()
}

// thumbprint is the key's RFC 7638 SHA-256 thumbprint, base64url without padding.
func thumbprint(public *rsa.PublicKey) (string, error) {
	sum, err := (&jose.JSONWebKey{Key: public}).Thumbprint(crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("compute the key's thumbprint: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}
