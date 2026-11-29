package toolproxyfake

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

// Credentials issues and checks the place's credentials naming an issuer, as a cluster's projected
// ServiceAccount tokens do (ISS-1): an ES256 JWT whose sub is the issuer.
type Credentials struct {
	Key *ecdsa.PrivateKey
}

// CredentialOptions shape an issued credential, so its refusals can be shown.
type CredentialOptions struct {
	// Audience is the credential's audience. Empty is v1alpha1.Audience. Also are audiences beside it.
	Audience string
	Also     []string
	// IssuedAt and Life are when it is issued and how long it lives. Zero is now and ten minutes.
	IssuedAt time.Time
	Life     time.Duration
}

// Issue is a credential naming issuer.
func (c *Credentials) Issue(issuer string, now time.Time, o CredentialOptions) (string, error) {
	if o.Audience == "" {
		o.Audience = v1alpha1.Audience
	}
	if o.IssuedAt.IsZero() {
		o.IssuedAt = now
	}
	if o.Life == 0 {
		o.Life = 10 * time.Minute
	}
	return sign(c.Key, jwt.Claims{
		Subject: issuer, Audience: append(jwt.Audience{o.Audience}, o.Also...),
		IssuedAt: jwt.NewNumericDate(o.IssuedAt), Expiry: jwt.NewNumericDate(o.IssuedAt.Add(o.Life)),
	})
}

// Verify answers the issuer credential names, where it verifies, is of v1alpha1.Audience, has not
// expired, names that audience alone, and lives at most an hour (ISS-1).
func (c *Credentials) Verify(credential string, now time.Time) (string, error) {
	parsed, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", errors.New("the credential is missing or no JWT")
	}
	var claims jwt.Claims
	if err := parsed.Claims(&c.Key.PublicKey, &claims); err != nil {
		return "", errors.New("the credential does not verify")
	}
	// iat and nbf are read with CredentialLeeway, and exp with none (ISS-1).
	if err := claims.ValidateWithLeeway(jwt.Expected{AnyAudience: jwt.Audience{v1alpha1.Audience}, Time: now}, v1alpha1.CredentialLeeway); err != nil {
		return "", errors.New("the credential is not yet valid, has expired or names another audience")
	}
	if len(claims.Audience) != 1 {
		return "", errors.New("the credential names more than one audience")
	}
	if claims.IssuedAt == nil || claims.Expiry == nil || !now.Before(claims.Expiry.Time()) {
		return "", errors.New("the credential carries no iat, or has expired")
	}
	if claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > v1alpha1.MaxTokenLife {
		return "", errors.New("the credential lives past an hour")
	}
	return claims.Subject, nil
}

// NewKey returns a new key to sign credentials or tool tokens with.
func NewKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

func sign(key *ecdsa.PrivateKey, claims any) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	return jwt.Signed(signer).Claims(claims).Serialize()
}

// tokenAudience is the audience of the tool tokens this proxy issues (TOKEN-1).
const tokenAudience = "garam-tool-proxy-token"

// tokenClaims are a tool token's: its bot, by UID in sub, and its tool.
type tokenClaims struct {
	jwt.Claims
	Namespace string `json:"ns"`
	Name      string `json:"name"`
	Tool      string `json:"tool"`
}

func issueToken(key *ecdsa.PrivateKey, r v1alpha1.TokenRequest, now time.Time, life time.Duration) (string, error) {
	return sign(key, tokenClaims{
		Claims: jwt.Claims{
			Subject: r.UID, Audience: jwt.Audience{tokenAudience},
			IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(life)),
		},
		Namespace: r.Namespace, Name: r.Name, Tool: r.Tool,
	})
}

func verifyToken(key *ecdsa.PrivateKey, token string, now time.Time) (tokenClaims, error) {
	parsed, err := jwt.ParseSigned(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return tokenClaims{}, err
	}
	var claims tokenClaims
	if err := parsed.Claims(&key.PublicKey, &claims); err != nil {
		return tokenClaims{}, err
	}
	if err := claims.ValidateWithLeeway(jwt.Expected{AnyAudience: jwt.Audience{tokenAudience}, Time: now}, 0); err != nil {
		return tokenClaims{}, err
	}
	if claims.Expiry == nil || claims.IssuedAt == nil || !now.Before(claims.Expiry.Time()) ||
		claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > v1alpha1.MaxTokenLife {
		return tokenClaims{}, errors.New("the token has expired, or lives past an hour")
	}
	return claims, nil
}
