package kube

import (
	"context"
	"fmt"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ClaimName is the name of a namespace's claim, the Lease naming the release that acts in it. The
// manager makes it, so the two read one name.
const ClaimName = "garam-connector-claim"

// Objects is a cache of the Bots, WorkspaceClasses and claims of the watched namespaces alone, which
// Bots reads from. It never writes.
type Objects struct {
	cache  cache.Cache
	client client.Client
}

var _ Claims = (*Objects)(nil)

// NewObjects returns Objects over the API server cfg reaches. Start runs the cache.
func NewObjects(cfg *rest.Config, namespaces []string) (*Objects, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("register the Kubernetes kinds: %w", err)
	}
	if err := botv1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("register the declared kinds: %w", err)
	}
	restricted := make(map[string]cache.Config, len(namespaces))
	for _, namespace := range namespaces {
		restricted[namespace] = cache.Config{}
	}
	objects, err := cache.New(cfg, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: restricted,
		ByObject: map[client.Object]cache.ByObject{
			// Only the claim of each namespace, never its other Leases.
			&coordinationv1.Lease{}: {Field: fields.OneTermEqualSelector("metadata.name", ClaimName)},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("build the cache of the watched namespaces: %w", err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme, Cache: &client.CacheOptions{Reader: objects}})
	if err != nil {
		return nil, fmt.Errorf("build the Kubernetes client: %w", err)
	}
	return &Objects{cache: objects, client: c}, nil
}

// Start watches the Bots, the WorkspaceClasses and the claims, and runs the cache until ctx ends.
func (o *Objects) Start(ctx context.Context) error {
	for _, object := range []client.Object{&botv1.Bot{}, &botv1.WorkspaceClass{}, &coordinationv1.Lease{}} {
		if _, err := o.cache.GetInformer(ctx, object); err != nil {
			return fmt.Errorf("watch %T: %w", object, err)
		}
	}
	return o.cache.Start(ctx)
}

// WaitForCacheSync waits until the cache Start runs holds the watched namespaces, and answers false
// where ctx ended first. Nothing is read before it.
func (o *Objects) WaitForCacheSync(ctx context.Context) bool {
	return o.cache.WaitForCacheSync(ctx)
}

// Reader reads the Bots and the WorkspaceClasses from the cache Start runs, never from the API server.
func (o *Objects) Reader() client.Reader { return o.client }

// Claim reads the claim of namespace from the cache: the release it names, and whether it exists.
func (o *Objects) Claim(ctx context.Context, namespace string) (string, bool, error) {
	var claim coordinationv1.Lease
	err := o.client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ClaimName}, &claim)
	switch {
	case apierrors.IsNotFound(err):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read the claim of %s: %w", namespace, err)
	case claim.Spec.HolderIdentity == nil:
		return "", true, nil
	}
	return *claim.Spec.HolderIdentity, true, nil
}
