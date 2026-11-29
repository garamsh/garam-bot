package issuercredential

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/sync/singleflight"
)

const (
	// keysFresh is how long the API server's keys are used before they are read again, and KeysRetry
	// how soon after a read a credential signed by a key not held reads them again.
	keysFresh = 5 * time.Minute
	KeysRetry = 10 * time.Second
	// keysTimeout bounds one read of the API server's keys.
	keysTimeout = 10 * time.Second
	// maxCredential bounds the credential read, as a projected ServiceAccount token is a few KiB.
	maxCredential = 16 << 10
)

// serviceAccountPrefix begins the sub of every ServiceAccount token, system:serviceaccount:<ns>:<name>.
const serviceAccountPrefix = "system:serviceaccount:"

var (
	// ErrCredential is an issuer's credential refused.
	ErrCredential = errors.New("the credential is refused")
	// ErrUnread is the API server's keys, or the credential's Pod, not read, which refuses no
	// credential: the service is unavailable until it reads them.
	ErrUnread = errors.New("the credential could not be checked")
	// errKeysUnread is the API server's keys not read.
	errKeysUnread = fmt.Errorf("%w: the API server's keys could not be read", ErrUnread)
)

// credentials verifies an issuer's credential: a projected ServiceAccount token of the service's
// audience, signed by the API server.
type credentials struct {
	keys Keys
	now  func() time.Time
	// audience is the one audience a credential names, maxLife how long it may live, and leeway the
	// clock skew its iat and nbf are read with. Its exp is read with none.
	audience string
	maxLife  time.Duration
	leeway   time.Duration

	reads singleflight.Group

	mu     sync.Mutex
	issuer Issuer
	readAt time.Time
	// failedAt is when the last read failed, zero once one succeeds. Until KeysRetry has passed, no
	// credential reads the keys again, so a failing API server is not read for every call.
	failedAt time.Time
}

// BoundPod is the Pod a projected ServiceAccount token names in its kubernetes.io claim.
type BoundPod struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// kubernetesClaims is the kubernetes.io claim of a projected ServiceAccount token.
type kubernetesClaims struct {
	Kubernetes *struct {
		Namespace      string    `json:"namespace"`
		Pod            *BoundPod `json:"pod"`
		ServiceAccount struct {
			Name string `json:"name"`
		} `json:"serviceaccount"`
	} `json:"kubernetes.io"`
}

// Verified is a credential that verified: the ServiceAccount it names, as <namespace>/<name>, its
// namespace, and the Pod it is bound to.
type Verified struct {
	Issuer    string
	Namespace string
	Pod       BoundPod
}

// verify answers the credential raw, or ErrCredential where it is missing, does not verify against the
// API server's keys, has expired, names another audience, lives longer than an hour, carries no iat, or
// is bound to no Pod of its ServiceAccount (ISS-1).
func (c *credentials) verify(ctx context.Context, raw string) (Verified, error) {
	if raw == "" || len(raw) > maxCredential {
		return Verified{}, fmt.Errorf("%w: it is missing or too long", ErrCredential)
	}
	v, err := c.check(ctx, raw)
	if err != nil && !errors.Is(err, errKeysUnread) {
		return Verified{}, fmt.Errorf("%w: %w", ErrCredential, err)
	}
	if err != nil {
		return Verified{}, err
	}
	return v, nil
}

func (c *credentials) check(ctx context.Context, raw string) (Verified, error) {
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256, jose.ES256})
	if err != nil {
		return Verified{}, errors.New("not a signed JWT")
	}
	if len(token.Headers) != 1 {
		return Verified{}, errors.New("not one signature")
	}
	issuer, err := c.issuerFor(ctx, token.Headers[0].KeyID)
	if err != nil {
		return Verified{}, err
	}
	var claims jwt.Claims
	var private kubernetesClaims
	if err := token.Claims(issuer.Keys, &claims, &private); err != nil {
		return Verified{}, errors.New("its signature does not verify")
	}
	now := c.now()
	if len(claims.Audience) != 1 {
		return Verified{}, errors.New("it names more than one audience")
	}
	expected := jwt.Expected{Issuer: issuer.URL, AnyAudience: jwt.Audience{c.audience}, Time: now}
	if err := claims.ValidateWithLeeway(expected, c.leeway); err != nil {
		return Verified{}, err
	}
	switch {
	case claims.Expiry == nil || claims.IssuedAt == nil:
		return Verified{}, errors.New("it carries no exp or no iat")
	case !now.Before(claims.Expiry.Time()):
		return Verified{}, errors.New("it has expired")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > c.maxLife:
		return Verified{}, fmt.Errorf("it lives longer than %v", c.maxLife)
	}
	namespace, name, ok := strings.Cut(strings.TrimPrefix(claims.Subject, serviceAccountPrefix), ":")
	if !strings.HasPrefix(claims.Subject, serviceAccountPrefix) || !ok || namespace == "" || name == "" ||
		strings.Contains(name, ":") {
		return Verified{}, errors.New("it names no ServiceAccount")
	}
	bound := private.Kubernetes
	if bound == nil || bound.Namespace != namespace || bound.ServiceAccount.Name != name ||
		bound.Pod == nil || bound.Pod.Name == "" || bound.Pod.UID == "" {
		return Verified{}, errors.New("it is bound to no Pod of its ServiceAccount")
	}
	return Verified{Issuer: namespace + "/" + name, Namespace: namespace, Pod: *bound.Pod}, nil
}

// issuerFor answers the issuer, read again where kid names no key held and the last read is old enough.
func (c *credentials) issuerFor(ctx context.Context, kid string) (Issuer, error) {
	c.mu.Lock()
	issuer, readAt, failedAt := c.issuer, c.readAt, c.failedAt
	c.mu.Unlock()
	now := c.now()
	held := len(issuer.Keys.Key(kid)) > 0
	// A key held and fresh is used though a later read failed, so a failing API server refuses no
	// credential the service could already check.
	if held && !readAt.IsZero() && now.Sub(readAt) < keysFresh {
		return issuer, nil
	}
	if !failedAt.IsZero() && now.Sub(failedAt) < KeysRetry {
		return Issuer{}, fmt.Errorf("%w: the last read failed less than %v ago", errKeysUnread, KeysRetry)
	}
	if !held && !readAt.IsZero() && now.Sub(readAt) < KeysRetry {
		return Issuer{}, errors.New("its key is not the API server's")
	}
	read, err, _ := c.reads.Do("keys", func() (any, error) {
		// The read is shared by every caller waiting on it, so it is not ended by the first one's
		// hanging up.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keysTimeout)
		defer cancel()
		read, err := c.keys.Keys(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.failedAt = c.now()
			return Issuer{}, err
		}
		c.issuer, c.readAt, c.failedAt = read, c.now(), time.Time{}
		return read, nil
	})
	if err != nil {
		return Issuer{}, fmt.Errorf("%w: %w", errKeysUnread, err)
	}
	issuer = read.(Issuer)
	if len(issuer.Keys.Key(kid)) == 0 {
		return Issuer{}, errors.New("its key is not the API server's")
	}
	return issuer, nil
}
