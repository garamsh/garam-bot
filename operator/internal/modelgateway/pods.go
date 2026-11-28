package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// podFresh is how long a Pod read live keeps its answer, taken or refused, before it is read again,
	// as interface 7's server keeps a credential's binding. A Pod deleted within it is refused once it
	// ends, and a credential of a Pod that is gone reads it at most once in it.
	podFresh = 10 * time.Second
	// podTimeout bounds one read of a Pod.
	podTimeout = 10 * time.Second
	// maxPodAnswers bounds the answers kept. Only the issuer's own credentials reach the read, so the
	// bound is met only by a caller holding many of them.
	maxPodAnswers = 4096
)

// errPodsUnread is the issuer's Pod not read, which refuses no credential: the issue surface is
// unavailable until it is read.
var errPodsUnread = errors.New("the issuer's Pod could not be read")

// Pods reads a Pod as the API server holds it now.
type Pods interface {
	// Pod answers the Pod name in namespace, and whether it exists and is live: one that has ended or
	// is being deleted is answered as none.
	Pod(ctx context.Context, namespace, name string) (Pod, bool, error)
}

// Pod is a Pod as the API server holds it.
type Pod struct {
	UID            string
	ServiceAccount string
}

// livePods checks that a credential's Pod is a live Pod of the credential's ServiceAccount (ISS-1).
type livePods struct {
	pods Pods
	now  func() time.Time

	reads singleflight.Group

	mu sync.Mutex
	// answers are the Pods read live, by their namespace and bound name and UID: whether each was
	// taken, and when it was read.
	answers map[livePod]podAnswer
}

type livePod struct {
	namespace string
	pod       boundPod
}

type podAnswer struct {
	taken  bool
	readAt time.Time
}

func newLivePods(pods Pods, now func() time.Time) *livePods {
	return &livePods{pods: pods, now: now, answers: map[livePod]podAnswer{}}
}

// check answers nil where v's Pod is a live Pod of v's ServiceAccount, of the UID v names; errCredential
// where it is not; and errPodsUnread where it could not be read. Each answer is kept for podFresh, and
// the callers waiting on one Pod share one read.
func (l *livePods) check(ctx context.Context, v verified) error {
	key := livePod{v.namespace, v.pod}
	if found, refused := l.held(key); found {
		return refused
	}
	read, err, _ := l.reads.Do(key.namespace+"/"+key.pod.Name+"/"+key.pod.UID, func() (any, error) {
		// The read is shared by every caller waiting on it, so it is not ended by the first one's
		// hanging up.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), podTimeout)
		defer cancel()
		pod, exists, err := l.pods.Pod(ctx, v.namespace, v.pod.Name)
		if err != nil {
			return false, err
		}
		taken := exists && pod.UID == v.pod.UID && v.namespace+"/"+pod.ServiceAccount == v.issuer
		l.keep(key, taken)
		return taken, nil
	})
	taken, ok := read.(bool)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errPodsUnread, err)
	case !ok || !taken:
		return fmt.Errorf("%w: its Pod is gone, ended, or another's", errCredential)
	}
	return nil
}

// held answers whether a fresh answer is kept for key, and its refusal where it refused, dropping the
// answers that are not fresh.
func (l *livePods) held(key livePod) (bool, error) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for at, answer := range l.answers {
		if now.Sub(answer.readAt) >= podFresh {
			delete(l.answers, at)
		}
	}
	answer, ok := l.answers[key]
	switch {
	case !ok:
		return false, nil
	case !answer.taken:
		return true, fmt.Errorf("%w: its Pod is gone, ended, or another's", errCredential)
	}
	return true, nil
}

// keep keeps an answer for key, where fewer than maxPodAnswers are kept.
func (l *livePods) keep(key livePod, taken bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.answers) < maxPodAnswers {
		l.answers[key] = podAnswer{taken: taken, readAt: l.now()}
	}
}
