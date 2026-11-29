package issuercredential

import (
	"context"
	"errors"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// Keys reads the keys the API server signs ServiceAccount tokens with, and the issuer it names them by.
type Keys interface {
	Keys(ctx context.Context) (Issuer, error)
}

// Issuer is the API server's ServiceAccount token issuer and its public keys.
type Issuer struct {
	// URL is the iss every ServiceAccount token the API server signs carries.
	URL  string
	Keys jose.JSONWebKeySet
}

// Config is what a Verifier checks credentials under.
type Config struct {
	// Keys reads the API server's keys, and Pods the Pod a credential is bound to.
	Keys Keys
	Pods Pods
	// Audience is the one audience a credential names, the service's own.
	Audience string
	// MaxLife bounds how long a credential lives, and Leeway the clock skew its iat and nbf are read
	// with. Its exp is read with none.
	MaxLife, Leeway time.Duration
	// Now is the clock. Nil is time.Now.
	Now func() time.Time
}

// Verifier checks an issuer's credential: a projected ServiceAccount token of the service's audience,
// signed by the API server and bound to a live Pod of its ServiceAccount.
type Verifier struct {
	credentials *credentials
	pods        *livePods
}

// New returns the Verifier under cfg.
func New(cfg Config) (*Verifier, error) {
	if cfg.Keys == nil || cfg.Pods == nil || cfg.Audience == "" || cfg.MaxLife <= 0 {
		return nil, errors.New("an issuer's credential needs the API server's keys, its Pods, an audience and a life")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Verifier{
		credentials: &credentials{
			keys: cfg.Keys, now: cfg.Now, audience: cfg.Audience, maxLife: cfg.MaxLife, leeway: cfg.Leeway,
		},
		pods: newLivePods(cfg.Pods, cfg.Now),
	}, nil
}

// Verify answers the credential raw, or ErrCredential where it is missing, does not verify against
// the API server's keys, has expired, names another audience or more than one, lives longer than
// MaxLife, carries no iat or exp, or is bound to no Pod of its ServiceAccount by its claims. It answers
// ErrUnread where the keys cannot be read. It reads no Pod: CheckPod does, once the caller knows the
// issuer is one whose namespace it may read.
func (v *Verifier) Verify(ctx context.Context, raw string) (Verified, error) {
	return v.credentials.verify(ctx, raw)
}

// CheckPod answers nil where the credential's Pod is a live Pod of its ServiceAccount, of the UID it
// names; ErrCredential where it is not; and ErrUnread where it could not be read. Each answer is kept
// for ten seconds, and the callers waiting on one Pod share one read.
func (v *Verifier) CheckPod(ctx context.Context, verified Verified) error {
	return v.pods.check(ctx, verified)
}
