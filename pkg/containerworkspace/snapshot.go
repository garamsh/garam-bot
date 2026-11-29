package containerworkspace

import (
	"context"
	"fmt"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Snapshot is refused: an engine's local volume cannot be snapshotted (SNAP-3).
func (p *Provider) Snapshot(context.Context, v1alpha1.Name, v1alpha1.Name) (v1alpha1.Snapshot, bool, error) {
	return v1alpha1.Snapshot{}, false, fmt.Errorf("%w: this provider takes no snapshot", v1alpha1.ErrUnsupported)
}

// GetSnapshot finds nothing: the provider holds no snapshot.
func (p *Provider) GetSnapshot(_ context.Context, name v1alpha1.Name) (v1alpha1.Snapshot, error) {
	return v1alpha1.Snapshot{}, fmt.Errorf("%w: snapshot %s", v1alpha1.ErrNotFound, name)
}

// DeleteSnapshot has nothing to delete, which is idempotent (SNAP-1).
func (p *Provider) DeleteSnapshot(context.Context, v1alpha1.Name) error { return nil }
