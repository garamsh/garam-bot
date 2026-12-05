package daemon

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/time/rate"

	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// placeAuth is what a server of the host child checks a request with: its place credential, its
// proof, the key pinned to its caller and the caller's limit. Interfaces 7 and 9 state the same
// credential, proof and pin rules, each with its own audience, so each server holds its own.
type placeAuth struct {
	origin   *url.URL
	audience string
	trust    func() (string, jose.JSONWebKeySet)
	every    rate.Limit
	burst    int
	now      func() time.Time
	started  time.Time

	mu     sync.Mutex
	pins   map[string]string
	proofs map[string]time.Time
	limits map[string]*rate.Limiter
}

func newPlaceAuth(origin, audience string, trust func() (string, jose.JSONWebKeySet), every rate.Limit, burst int, now func() time.Time) (*placeAuth, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return nil, fmt.Errorf("the origin %q is not an https URL", origin)
	}
	return &placeAuth{
		origin: parsed, audience: audience, trust: trust, every: every, burst: burst, now: now,
		// A credential's iat is in whole seconds.
		started: now().Truncate(time.Second),
		pins:    map[string]string{}, proofs: map[string]time.Time{}, limits: map[string]*rate.Limiter{},
	}, nil
}

// pin pins thumbprint to caller where it has none, and reports whether it is the pinned key (PIN-1).
func (a *placeAuth) pin(caller, thumbprint string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	pinned, held := a.pins[caller]
	if !held {
		a.pins[caller] = thumbprint
	}
	return !held || pinned == thumbprint
}

// verify answers the instance a credential names, where it is one the place signed for this server
// since it started, lives an hour at most, and has not expired (CRED-2).
func (a *placeAuth) verify(credential string) (string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	issuer, keys := a.trust()
	var claims jwt.Claims
	if err := token.Claims(keys, &claims); err != nil {
		return "", err
	}
	// No leeway: CRED-2 takes no credential past its exp.
	expected := jwt.Expected{Issuer: issuer, AnyAudience: jwt.Audience{a.audience}, Time: a.now()}
	if err := claims.ValidateWithLeeway(expected, 0); err != nil {
		return "", err
	}
	switch {
	case len(claims.Audience) != 1:
		return "", errors.New("the credential names more than one audience")
	case claims.Expiry == nil || claims.IssuedAt == nil || claims.Subject == "":
		return "", errors.New("the credential names no instance, or no exp or iat")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > hosting.MaxCredentialLife:
		return "", errors.New("the credential lives longer than an hour")
	case claims.IssuedAt.Time().Before(a.started):
		return "", errors.New("the credential was issued before the server started")
	}
	return claims.Subject, nil
}

// proofKey verifies the request's one proof for its method, URL and credential, and answers its key's
// thumbprint (PROOF-1).
func (a *placeAuth) proofKey(r *http.Request, credential string) (string, error) {
	proofs := r.Header.Values(hosting.HeaderProof)
	if len(proofs) != 1 || len(proofs[0]) > maxProofBytes {
		return "", errors.New("not one proof")
	}
	signed, err := jose.ParseSignedCompact(proofs[0], []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return "", errors.New("not one ES256 signature")
	}
	header := signed.Signatures[0].Header
	if header.JSONWebKey == nil || !header.JSONWebKey.IsPublic() || header.ExtraHeaders[jose.HeaderType] != "dpop+jwt" {
		return "", errors.New("no public jwk, or not a dpop+jwt")
	}
	if _, ok := header.JSONWebKey.Key.(*ecdsa.PublicKey); !ok {
		return "", errors.New("the jwk is not an EC key")
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		return "", errors.New("the proof does not verify")
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		IAT int64  `json:"iat"`
		JTI string `json:"jti"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errors.New("the proof's claims are not JSON")
	}
	htu, err := url.Parse(claims.HTU)
	if err != nil || htu.Scheme != a.origin.Scheme || htu.Host != a.origin.Host || htu.Path != r.URL.Path || htu.RawQuery != "" {
		return "", errors.New("the proof names another URL")
	}
	digest := sha256.Sum256([]byte(credential))
	now := a.now()
	switch {
	case claims.HTM != r.Method:
		return "", errors.New("the proof names another method")
	case claims.ATH != base64.RawURLEncoding.EncodeToString(digest[:]):
		return "", errors.New("the proof names another credential")
	case claims.JTI == "" || now.Sub(time.Unix(claims.IAT, 0)).Abs() > hosting.ProofWindow:
		return "", errors.New("the proof has no jti, or is outside its window")
	}
	sum, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for jti, seen := range a.proofs {
		if now.Sub(seen) > hosting.ProofMemory {
			delete(a.proofs, jti)
		}
	}
	if _, seen := a.proofs[claims.JTI]; seen {
		return "", errors.New("the proof's jti was seen")
	}
	a.proofs[claims.JTI] = now
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

// forget drops a pin and a limit, either of which may be empty.
func (a *placeAuth) forget(pin, limit string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.pins, pin)
	delete(a.limits, limit)
}

func (a *placeAuth) limiter(subject string) *rate.Limiter {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.limits[subject]
	if !ok {
		l = rate.NewLimiter(a.every, a.burst)
		a.limits[subject] = l
	}
	return l
}
