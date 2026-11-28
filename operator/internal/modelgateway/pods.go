package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// podFresh is how long a Pod read live keeps its credentials taken before it is read again, as
	// interface 7's server keeps a credential's binding. A Pod deleted within it is refused once it ends.
	podFresh = 10 * time.Second
	// podTimeout bounds one read of a Pod.
	podTimeout = 10 * time.Second
)

// errPodsUnread is the issuer's Pod not read, which refuses no credential: the issue surface is
// unavailable until it is read.
var errPodsUnread = errors.New("the issuer's Pod could not be read")

// Pods reads a Pod as the API server holds it now.
type Pods interface {
	// Pod answers the Pod name in namespace, and whether it exists.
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

	mu sync.Mutex
	// live are the Pods read live, by their namespace and bound name and UID, and when.
	live map[livePod]time.Time
}

type livePod struct {
	namespace string
	pod       boundPod
}

func newLivePods(pods Pods, now func() time.Time) *livePods {
	return &livePods{pods: pods, now: now, live: map[livePod]time.Time{}}
}

// check answers nil where v's Pod is a Pod of v's ServiceAccount, of the UID v names, read at most
// podFresh ago; errCredential where it is not; and errPodsUnread where it could not be read.
func (l *livePods) check(ctx context.Context, v verified) error {
	key := livePod{v.namespace, v.pod}
	now := l.now()
	l.mu.Lock()
	for held, at := range l.live {
		if now.Sub(at) >= podFresh {
			delete(l.live, held)
		}
	}
	_, fresh := l.live[key]
	l.mu.Unlock()
	if fresh {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, podTimeout)
	defer cancel()
	pod, exists, err := l.pods.Pod(ctx, v.namespace, v.pod.Name)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", errPodsUnread, err)
	case !exists || pod.UID != v.pod.UID:
		return fmt.Errorf("%w: its Pod is gone", errCredential)
	case v.namespace+"/"+pod.ServiceAccount != v.issuer:
		return fmt.Errorf("%w: its Pod runs under another ServiceAccount", errCredential)
	}
	l.mu.Lock()
	l.live[key] = now
	l.mu.Unlock()
	return nil
}
