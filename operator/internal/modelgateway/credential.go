package modelgateway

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

	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
)

const (
	// leeway is the clock skew a credential's iat and nbf are read with, within ISS-1's bound. Its exp
	// is read with none.
	leeway = gateway.CredentialLeeway
	// keysFresh is how long the API server's keys are used before they are read again, and keysRetry
	// how soon after a read a credential signed by a key not held reads them again.
	keysFresh = 5 * time.Minute
	keysRetry = 10 * time.Second
	// keysTimeout bounds one read of the API server's keys.
	keysTimeout = 10 * time.Second
	// maxCredential bounds the credential read, as a projected ServiceAccount token is a few KiB.
	maxCredential = 16 << 10
)

// serviceAccountPrefix begins the sub of every ServiceAccount token, system:serviceaccount:<ns>:<name>.
const serviceAccountPrefix = "system:serviceaccount:"

var (
	// errCredential is an issuer's credential refused (ISS-1).
	errCredential = errors.New("the credential is refused")
	// errKeysUnread is the API server's keys not read, which refuses no credential: the gateway is
	// unavailable until it reads them.
	errKeysUnread = errors.New("the API server's keys could not be read")
)

// credentials verifies an issuer's credential: a projected ServiceAccount token of gateway.Audience,
// signed by the API server.
type credentials struct {
	keys Keys
	now  func() time.Time

	reads singleflight.Group

	mu     sync.Mutex
	issuer Issuer
	readAt time.Time
	// failedAt is when the last read failed, zero once one succeeds. Until keysRetry has passed, no
	// credential reads the keys again, so a failing API server is not read for every call.
	failedAt time.Time
}

// boundPod is the Pod a projected ServiceAccount token names in its kubernetes.io claim.
type boundPod struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// kubernetesClaims is the kubernetes.io claim of a projected ServiceAccount token.
type kubernetesClaims struct {
	Kubernetes *struct {
		Namespace      string    `json:"namespace"`
		Pod            *boundPod `json:"pod"`
		ServiceAccount struct {
			Name string `json:"name"`
		} `json:"serviceaccount"`
	} `json:"kubernetes.io"`
}

// verified is a credential that verified: the ServiceAccount it names, as <namespace>/<name>, and the
// Pod it is bound to.
type verified struct {
	issuer    string
	namespace string
	pod       boundPod
}

// verify answers the credential raw, or errCredential where it is missing, does not verify against the
// API server's keys, has expired, names another audience, lives longer than an hour, carries no iat, or
// is bound to no Pod of its ServiceAccount (ISS-1).
func (c *credentials) verify(ctx context.Context, raw string) (verified, error) {
	if raw == "" || len(raw) > maxCredential {
		return verified{}, fmt.Errorf("%w: it is missing or too long", errCredential)
	}
	v, err := c.check(ctx, raw)
	if err != nil && !errors.Is(err, errKeysUnread) {
		return verified{}, fmt.Errorf("%w: %w", errCredential, err)
	}
	if err != nil {
		return verified{}, err
	}
	return v, nil
}

func (c *credentials) check(ctx context.Context, raw string) (verified, error) {
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256, jose.ES256})
	if err != nil {
		return verified{}, errors.New("not a signed JWT")
	}
	if len(token.Headers) != 1 {
		return verified{}, errors.New("not one signature")
	}
	issuer, err := c.issuerFor(ctx, token.Headers[0].KeyID)
	if err != nil {
		return verified{}, err
	}
	var claims jwt.Claims
	var private kubernetesClaims
	if err := token.Claims(issuer.Keys, &claims, &private); err != nil {
		return verified{}, errors.New("its signature does not verify")
	}
	now := c.now()
	if len(claims.Audience) != 1 {
		return verified{}, errors.New("it names more than one audience")
	}
	expected := jwt.Expected{Issuer: issuer.URL, AnyAudience: jwt.Audience{gateway.Audience}, Time: now}
	if err := claims.ValidateWithLeeway(expected, leeway); err != nil {
		return verified{}, err
	}
	switch {
	case claims.Expiry == nil || claims.IssuedAt == nil:
		return verified{}, errors.New("it carries no exp or no iat")
	case !now.Before(claims.Expiry.Time()):
		return verified{}, errors.New("it has expired")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > gateway.MaxTokenLife:
		return verified{}, fmt.Errorf("it lives longer than %v", gateway.MaxTokenLife)
	}
	namespace, name, ok := strings.Cut(strings.TrimPrefix(claims.Subject, serviceAccountPrefix), ":")
	if !strings.HasPrefix(claims.Subject, serviceAccountPrefix) || !ok || namespace == "" || name == "" ||
		strings.Contains(name, ":") {
		return verified{}, errors.New("it names no ServiceAccount")
	}
	bound := private.Kubernetes
	if bound == nil || bound.Namespace != namespace || bound.ServiceAccount.Name != name ||
		bound.Pod == nil || bound.Pod.Name == "" || bound.Pod.UID == "" {
		return verified{}, errors.New("it is bound to no Pod of its ServiceAccount")
	}
	return verified{issuer: namespace + "/" + name, namespace: namespace, pod: *bound.Pod}, nil
}

// issuerFor answers the issuer, read again where kid names no key held and the last read is old enough.
func (c *credentials) issuerFor(ctx context.Context, kid string) (Issuer, error) {
	c.mu.Lock()
	issuer, readAt, failedAt := c.issuer, c.readAt, c.failedAt
	c.mu.Unlock()
	if !failedAt.IsZero() && c.now().Sub(failedAt) < keysRetry {
		return Issuer{}, fmt.Errorf("%w: the last read failed less than %v ago", errKeysUnread, keysRetry)
	}
	age := c.now().Sub(readAt)
	held := len(issuer.Keys.Key(kid)) > 0
	if !readAt.IsZero() && (held && age < keysFresh || !held && age < keysRetry) {
		if !held {
			return Issuer{}, errors.New("its key is not the API server's")
		}
		return issuer, nil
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
