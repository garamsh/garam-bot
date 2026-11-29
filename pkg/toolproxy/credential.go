package toolproxy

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

	toolproxy "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

const (
	// keysFresh is how long the place's keys are used before they are read again, and keysRetry how
	// soon after a read a credential signed by a key not held reads them again.
	keysFresh = 5 * time.Minute
	keysRetry = 10 * time.Second
	// readTimeout bounds one read of the keys or of a Pod.
	readTimeout = 10 * time.Second
	// podFresh is how long a Pod's answer, taken or refused, is kept before it is read again.
	podFresh = 10 * time.Second
	// maxPodAnswers bounds the Pod answers kept. Only the served issuer's credentials reach the read.
	maxPodAnswers = 4096
	// maxCredential bounds the credential read, as a projected ServiceAccount token is a few KiB.
	maxCredential = 16 << 10
)

var (
	// errCredential is an issuer's credential refused (ISS-1).
	errCredential = errors.New("the issuer's credential is refused")
	// errUnread is the keys or the Pod not read, which refuses no credential: the issue surface is
	// unavailable until they are read.
	errUnread = errors.New("the issuer's credential could not be checked")
)

// credential is a credential that verified: the issuer its sub names, and the Pod it is bound to,
// where it names one.
type credential struct {
	issuer string
	pod    *boundPod
}

// boundPod is the Pod a projected ServiceAccount token names in its kubernetes.io claim.
type boundPod struct {
	namespace, name, uid string
}

// kubernetesClaims is the kubernetes.io claim of a projected ServiceAccount token.
type kubernetesClaims struct {
	Kubernetes *struct {
		Namespace string `json:"namespace"`
		Pod       *struct {
			Name string `json:"name"`
			UID  string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// credentials verifies an issuer's credential under ISS-1's rules, against the place's keys.
type credentials struct {
	keys Keys
	now  func() time.Time

	reads singleflight.Group
	mu    sync.Mutex
	set   jose.JSONWebKeySet
	// readAt is when the keys were last read, and failedAt when the last read failed, zero once one
	// succeeds. Until keysRetry has passed after a failure, no credential reads the keys again, so a
	// failing place is not read for every call; a key held and fresh is still used.
	readAt, failedAt time.Time
}

// verify answers credential raw, or errCredential where it is missing, does not verify against the
// place's keys, names another audience than interface 8's or more than one, carries no iat or no exp,
// has expired, or lives longer than an hour. Its iat and nbf are read with CredentialLeeway, and its
// exp with none. It answers errUnread where the keys could not be read.
func (c *credentials) verify(ctx context.Context, raw string) (credential, error) {
	if raw == "" || len(raw) > maxCredential {
		return credential{}, fmt.Errorf("%w: it is missing or too long", errCredential)
	}
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.ES256, jose.RS256})
	if err != nil || len(token.Headers) != 1 {
		return credential{}, fmt.Errorf("%w: it is no JWT of one signature", errCredential)
	}
	set, err := c.keysFor(ctx, token.Headers[0].KeyID)
	if err != nil {
		return credential{}, err
	}
	var claims jwt.Claims
	var private kubernetesClaims
	if err := token.Claims(set, &claims, &private); err != nil {
		return credential{}, fmt.Errorf("%w: its signature does not verify", errCredential)
	}
	now := c.now()
	switch {
	case len(claims.Audience) != 1:
		return credential{}, fmt.Errorf("%w: it names more than one audience", errCredential)
	case claims.ValidateWithLeeway(jwt.Expected{AnyAudience: jwt.Audience{toolproxy.Audience}, Time: now}, toolproxy.CredentialLeeway) != nil:
		return credential{}, fmt.Errorf("%w: its audience or its times are refused", errCredential)
	case claims.Expiry == nil || claims.IssuedAt == nil:
		return credential{}, fmt.Errorf("%w: it carries no exp or no iat", errCredential)
	case !now.Before(claims.Expiry.Time()):
		return credential{}, fmt.Errorf("%w: it has expired", errCredential)
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > toolproxy.MaxTokenLife:
		return credential{}, fmt.Errorf("%w: it lives longer than an hour", errCredential)
	case claims.Subject == "":
		return credential{}, fmt.Errorf("%w: it names no issuer", errCredential)
	}
	verified := credential{issuer: claims.Subject}
	if bound := private.Kubernetes; bound != nil && bound.Pod != nil {
		verified.pod = &boundPod{namespace: bound.Namespace, name: bound.Pod.Name, uid: bound.Pod.UID}
	}
	return verified, nil
}

// keysFor answers the place's keys, read again where kid names no key held and the last read is old
// enough.
func (c *credentials) keysFor(ctx context.Context, kid string) (jose.JSONWebKeySet, error) {
	c.mu.Lock()
	set, readAt, failedAt := c.set, c.readAt, c.failedAt
	c.mu.Unlock()
	now := c.now()
	held := len(set.Key(kid)) > 0
	// A key held and fresh is used though a later read failed, so a failing place refuses no credential
	// it could already check.
	if held && !readAt.IsZero() && now.Sub(readAt) < keysFresh {
		return set, nil
	}
	if !failedAt.IsZero() && now.Sub(failedAt) < keysRetry {
		return jose.JSONWebKeySet{}, fmt.Errorf("%w: the last read of the keys failed less than %v ago", errUnread, keysRetry)
	}
	if !held && !readAt.IsZero() && now.Sub(readAt) < keysRetry {
		return jose.JSONWebKeySet{}, fmt.Errorf("%w: its key is not the place's", errCredential)
	}
	read, err, _ := c.reads.Do("keys", func() (any, error) {
		// The read is shared by every caller waiting on it, so the first one's hanging up ends none.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
		defer cancel()
		read, err := c.keys.Keys(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.failedAt = c.now()
			return jose.JSONWebKeySet{}, err
		}
		c.set, c.readAt, c.failedAt = read, c.now(), time.Time{}
		return read, nil
	})
	if err != nil {
		return jose.JSONWebKeySet{}, fmt.Errorf("%w: %w", errUnread, err)
	}
	set = read.(jose.JSONWebKeySet)
	if len(set.Key(kid)) == 0 {
		return jose.JSONWebKeySet{}, fmt.Errorf("%w: its key is not the place's", errCredential)
	}
	return set, nil
}

// livePods checks that a credential's Pod is live, and keeps each answer for podFresh.
type livePods struct {
	pods Pods
	now  func() time.Time

	reads   singleflight.Group
	mu      sync.Mutex
	answers map[boundPod]podAnswer
}

type podAnswer struct {
	live   bool
	readAt time.Time
}

// check answers nil where the issuer's credential is bound to a live Pod of its namespace, the
// issuer's, errCredential where it is bound to none or to one that is not live, and errUnread where
// the Pod could not be read. The issuer's sub is system:serviceaccount:<namespace>:<name>, so the
// Pod's namespace is read from it, never from the claim alone.
func (l *livePods) check(ctx context.Context, verified credential) error {
	namespace, _, ok := strings.Cut(strings.TrimPrefix(verified.issuer, "system:serviceaccount:"), ":")
	pod := verified.pod
	if !ok || pod == nil || pod.namespace != namespace || pod.name == "" || pod.uid == "" {
		return fmt.Errorf("%w: it is bound to no Pod of its issuer's namespace", errCredential)
	}
	if live, found := l.held(*pod); found {
		if !live {
			return fmt.Errorf("%w: its Pod is gone, ended, or another's", errCredential)
		}
		return nil
	}
	read, err, _ := l.reads.Do(pod.namespace+"/"+pod.name+"/"+pod.uid, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
		defer cancel()
		live, err := l.pods.PodLive(ctx, pod.namespace, pod.name, pod.uid)
		if err == nil {
			l.keep(*pod, live)
		}
		return live, err
	})
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errUnread, err)
	case !read.(bool):
		return fmt.Errorf("%w: its Pod is gone, ended, or another's", errCredential)
	}
	return nil
}

// held answers the fresh answer kept for pod, dropping the answers that are not fresh.
func (l *livePods) held(pod boundPod) (live, found bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for at, answer := range l.answers {
		if now.Sub(answer.readAt) >= podFresh {
			delete(l.answers, at)
		}
	}
	answer, found := l.answers[pod]
	return answer.live, found
}

// keep keeps an answer for pod, where fewer than maxPodAnswers are kept.
func (l *livePods) keep(pod boundPod, live bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.answers == nil {
		l.answers = map[boundPod]podAnswer{}
	}
	if len(l.answers) < maxPodAnswers {
		l.answers[pod] = podAnswer{live: live, readAt: l.now()}
	}
}
