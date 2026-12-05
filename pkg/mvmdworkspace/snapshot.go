package mvmdworkspace

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// snapshot returns the disk snapshot of this place's name, or nil.
func (p *Provider) snapshot(ctx context.Context, name v1alpha1.Name) (*mvmd.DiskSnapshot, error) {
	res, err := p.client.ListDiskSnapshots(ctx, &mvmd.ListDiskSnapshotsRequest{})
	if err != nil {
		return nil, translate("list disk snapshots", err)
	}
	for _, s := range res.GetDiskSnapshots() {
		if s.GetId() == p.id(name) {
			return s, nil
		}
	}

	return nil, nil
}

// snapshotOf reads a snapshot. Its disk names the workspace it was taken of, and mvmd records it
// only once it is whole.
func (p *Provider) snapshotOf(name v1alpha1.Name, s *mvmd.DiskSnapshot) v1alpha1.Snapshot {
	of, _ := p.nameOf(strings.TrimSuffix(s.GetDiskId(), dataSuffix))

	return v1alpha1.Snapshot{Name: name, Workspace: of, DiskBytes: s.GetSizeBytes(), Phase: v1alpha1.SnapshotReady}
}

// Snapshot takes the data disk of the workspace of (SNAP-1).
func (p *Provider) Snapshot(ctx context.Context, name, of v1alpha1.Name) (v1alpha1.Snapshot, bool, error) {
	for _, n := range []v1alpha1.Name{name, of} {
		if _, err := v1alpha1.ParseName(string(n)); err != nil {
			return v1alpha1.Snapshot{}, false, err
		}
	}
	p.changing.Lock()
	defer p.changing.Unlock()
	held, err := p.snapshot(ctx, name)
	if err != nil {
		return v1alpha1.Snapshot{}, false, err
	}
	if held != nil {
		if held.GetDiskId() != p.diskID(of) {
			return v1alpha1.Snapshot{}, false, fmt.Errorf("%w: snapshot %s is of another workspace", v1alpha1.ErrConflict, name)
		}

		return p.snapshotOf(name, held), false, nil
	}
	if _, _, err := p.record(ctx, of); err != nil {
		return v1alpha1.Snapshot{}, false, err
	}
	res, err := p.client.SnapshotDisk(ctx, &mvmd.SnapshotDiskRequest{DiskId: p.diskID(of), SnapshotId: p.id(name), RequestId: rand.Text()})
	if err != nil {
		return v1alpha1.Snapshot{}, false, translate("snapshot the data disk", err)
	}

	return p.snapshotOf(name, res.GetDiskSnapshot()), true, nil
}

// GetSnapshot returns the snapshot name.
func (p *Provider) GetSnapshot(ctx context.Context, name v1alpha1.Name) (v1alpha1.Snapshot, error) {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return v1alpha1.Snapshot{}, err
	}
	held, err := p.snapshot(ctx, name)
	if err != nil {
		return v1alpha1.Snapshot{}, err
	}
	if held == nil {
		return v1alpha1.Snapshot{}, fmt.Errorf("%w: snapshot %s", v1alpha1.ErrNotFound, name)
	}

	return p.snapshotOf(name, held), nil
}

// DeleteSnapshot removes the snapshot name, and one already gone is no error.
func (p *Provider) DeleteSnapshot(ctx context.Context, name v1alpha1.Name) error {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return err
	}
	if _, err := p.client.DeleteDiskSnapshot(ctx, &mvmd.DeleteDiskSnapshotRequest{SnapshotId: p.id(name)}); err != nil && !notFound(err) {
		return translate("delete disk snapshot "+p.id(name), err)
	}

	return nil
}
