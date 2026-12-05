package mvmdworkspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Create makes the workspace: its data disk and its Machine, started (LIFE-1, LIFE-2).
func (p *Provider) Create(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec) (v1alpha1.Workspace, bool, error) {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if err := spec.Check(); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	annotations, err := annotationsOf(spec)
	if err != nil {
		return v1alpha1.Workspace{}, false, err
	}

	p.changing.Lock()
	defer p.changing.Unlock()
	machine, err := p.inspect(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if machine != nil {
		return p.createAgain(ctx, name, spec, machine)
	}
	if err := p.checkSnapshot(ctx, spec); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if err := p.build(ctx, name, spec, annotations); err != nil {
		// What a failed Create made is not left, and ctx may be why it failed.
		if rmErr := p.remove(context.WithoutCancel(ctx), name); rmErr != nil {
			err = errors.Join(err, rmErr)
		}

		return v1alpha1.Workspace{}, false, err
	}
	ws, err := p.Get(ctx, name)

	return ws, err == nil, err
}

// createAgain answers a Create of a name that has a Machine: the same spec is the same
// workspace, and another is a conflict.
func (p *Provider) createAgain(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec, m *mvmd.Machine) (v1alpha1.Workspace, bool, error) {
	held, ours, err := specOf(m)
	if err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if !ours {
		return v1alpha1.Workspace{}, false, fmt.Errorf("%w: %s was made by another creator", v1alpha1.ErrConflict, name)
	}
	if !v1alpha1.SameSpec(held, spec) {
		return v1alpha1.Workspace{}, false, fmt.Errorf("%w: %s holds another spec", v1alpha1.ErrConflict, name)
	}
	// A Create cut short between making the Machine and starting it leaves it never started.
	if m.GetState() == mvmd.MachineState_MACHINE_STATE_CREATED {
		if err := p.start(ctx, name); err != nil {
			return v1alpha1.Workspace{}, false, err
		}
	}
	ws, err := p.Get(ctx, name)

	return ws, false, err
}

// checkSnapshot refuses a spec whose snapshot is missing or of another size (SNAP-2), which mvmd
// takes where the disk is larger.
func (p *Provider) checkSnapshot(ctx context.Context, spec v1alpha1.Spec) error {
	if spec.FromSnapshot == "" {
		return nil
	}
	held, err := p.snapshot(ctx, spec.FromSnapshot)
	if err != nil {
		return err
	}
	if held == nil {
		return fmt.Errorf("%w: %s", v1alpha1.ErrSnapshotNotFound, spec.FromSnapshot)
	}
	if held.GetSizeBytes() != spec.Resources.DiskBytes {
		return fmt.Errorf("%w: snapshot %s is of %d bytes, not %d", v1alpha1.ErrInvalid, spec.FromSnapshot, held.GetSizeBytes(), spec.Resources.DiskBytes)
	}

	return nil
}

// build makes the objects of a workspace that has no Machine, and starts it.
func (p *Provider) build(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec, annotations map[string]string) error {
	repository, digest, _ := strings.Cut(spec.Image, "@")
	if _, err := p.client.PullImage(ctx, &mvmd.PullImageRequest{Image: &mvmd.ImageRef{Repository: repository, Digest: digest}}); err != nil {
		if notFound(err) {
			return fmt.Errorf("%w: image %s: %v", v1alpha1.ErrInvalid, spec.Image, err)
		}

		return translate("pull "+spec.Image, err)
	}
	// A disk a failed Create of this name left is not this workspace's data.
	if err := p.removeDisk(ctx, name); err != nil {
		return err
	}
	disk := &mvmd.CreateDiskRequest{
		DiskId:     p.diskID(name),
		RequestId:  rand.Text(),
		SizeBytes:  spec.Resources.DiskBytes,
		Filesystem: mvmd.Filesystem_FILESYSTEM_EXT4,
	}
	if spec.FromSnapshot != "" {
		disk.FromSnapshotId = p.id(spec.FromSnapshot)
	}
	if _, err := p.client.CreateDisk(ctx, disk); err != nil {
		if notFound(err) {
			return fmt.Errorf("%w: %s: %v", v1alpha1.ErrSnapshotNotFound, spec.FromSnapshot, err)
		}

		return translate("create the data disk", err)
	}
	if _, err := p.client.CreateMachine(ctx, p.machineRequest(name, spec, digest, annotations)); err != nil {
		return translate("create the Machine", err)
	}

	return p.start(ctx, name)
}

func (p *Provider) machineRequest(name v1alpha1.Name, spec v1alpha1.Spec, digest string, annotations map[string]string) *mvmd.CreateMachineRequest {
	env := make([]*mvmd.EnvVar, 0, len(spec.Env))
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		env = append(env, &mvmd.EnvVar{Name: k, Value: spec.Env[k]})
	}

	// No user is set: the workload and Exec run as the image's.
	return &mvmd.CreateMachineRequest{
		MachineId:     p.id(name),
		RequestId:     rand.Text(),
		ImageDigest:   digest,
		Resources:     &mvmd.Resources{CpuCount: spec.Resources.CPU, MemoryBytes: spec.Resources.MemoryBytes},
		RootDiskBytes: p.cfg.RootDiskBytes,
		Disks:         []*mvmd.DiskAttachment{{DiskId: p.diskID(name), MountPath: v1alpha1.DataPath}},
		NetworkPolicy: p.policy(spec),
		Env:           env,
		Annotations:   annotations,
	}
}

// policy allows the spec's egress rules out, and in only the host's connections to the spec's
// ports (NET-1, DIAL-1).
func (p *Provider) policy(spec v1alpha1.Spec) *mvmd.NetworkPolicy {
	policy := &mvmd.NetworkPolicy{}
	for _, r := range spec.Egress {
		rule := &mvmd.NetworkRule{Prefix: r.Prefix.String(), Protocol: mvmd.Protocol_PROTOCOL_TCP}
		if r.Protocol == v1alpha1.ProtocolUDP {
			rule.Protocol = mvmd.Protocol_PROTOCOL_UDP
		}
		for _, ports := range r.Ports {
			rule.Ports = append(rule.Ports, &mvmd.PortRange{First: uint32(ports.First), Last: uint32(ports.Last)})
		}
		policy.Egress = append(policy.Egress, rule)
	}
	// A rule with no ports admits every port, so a spec with none gets no rule.
	if len(spec.Ports) > 0 {
		rule := &mvmd.NetworkRule{
			Prefix:   netip.PrefixFrom(p.cfg.Gateway, p.cfg.Gateway.BitLen()).String(),
			Protocol: mvmd.Protocol_PROTOCOL_TCP,
		}
		for _, port := range spec.Ports {
			rule.Ports = append(rule.Ports, &mvmd.PortRange{First: uint32(port), Last: uint32(port)})
		}
		policy.Ingress = []*mvmd.NetworkRule{rule}
	}

	return policy
}

// inspect returns the Machine named for the workspace, whoever made it, or nil.
func (p *Provider) inspect(ctx context.Context, name v1alpha1.Name) (*mvmd.Machine, error) {
	res, err := p.client.InspectMachine(ctx, &mvmd.InspectMachineRequest{MachineId: p.id(name)})
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, translate("inspect Machine "+p.id(name), err)
	}

	return res.GetMachine(), nil
}

// record returns the Machine of the workspace name and the spec it records, or ErrNotFound.
func (p *Provider) record(ctx context.Context, name v1alpha1.Name) (*mvmd.Machine, v1alpha1.Spec, error) {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return nil, v1alpha1.Spec{}, err
	}
	m, err := p.inspect(ctx, name)
	if err != nil {
		return nil, v1alpha1.Spec{}, err
	}
	if m != nil {
		spec, ours, err := specOf(m)
		if err != nil || ours {
			return m, spec, err
		}
	}

	return nil, v1alpha1.Spec{}, fmt.Errorf("%w: workspace %s", v1alpha1.ErrNotFound, name)
}

// Get returns the workspace name (LIFE-2).
func (p *Provider) Get(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	m, spec, err := p.record(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, err
	}

	return workspaceOf(name, spec, m), nil
}

// List returns every workspace of the place, ordered by name (LIFE-2).
func (p *Provider) List(ctx context.Context) ([]v1alpha1.Workspace, error) {
	res, err := p.client.ListMachines(ctx, &mvmd.ListMachinesRequest{})
	if err != nil {
		return nil, translate("list Machines", err)
	}
	list := []v1alpha1.Workspace{}
	for _, m := range res.GetMachines() {
		name, found := p.nameOf(m.GetId())
		if !found {
			continue
		}
		spec, ours, err := specOf(m)
		if err != nil {
			return nil, err
		}
		if ours {
			list = append(list, workspaceOf(name, spec, m))
		}
	}
	slices.SortFunc(list, func(a, b v1alpha1.Workspace) int { return strings.Compare(string(a.Name), string(b.Name)) })

	return list, nil
}

// start arms the deadline, which a reboot of the host disarms, and starts the Machine.
func (p *Provider) start(ctx context.Context, name v1alpha1.Name) error {
	if err := p.renew(ctx); err != nil {
		return err
	}
	if _, err := p.client.StartMachine(ctx, &mvmd.StartMachineRequest{MachineId: p.id(name)}); err != nil {
		return translate("start Machine "+p.id(name), err)
	}

	return nil
}

// Start starts the workspace's Machine (LIFE-3).
func (p *Provider) Start(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	if _, _, err := p.record(ctx, name); err != nil {
		return v1alpha1.Workspace{}, err
	}
	if err := p.start(ctx, name); err != nil {
		return v1alpha1.Workspace{}, err
	}

	return p.Get(ctx, name)
}

// Stop ends the workspace's Machine after grace and keeps it and its disk (LIFE-3).
func (p *Provider) Stop(ctx context.Context, name v1alpha1.Name, grace time.Duration) (v1alpha1.Workspace, error) {
	if _, _, err := p.record(ctx, name); err != nil {
		return v1alpha1.Workspace{}, err
	}
	if _, err := p.client.StopMachine(ctx, &mvmd.StopMachineRequest{MachineId: p.id(name), GracePeriod: durationpb.New(grace)}); err != nil {
		return v1alpha1.Workspace{}, translate("stop Machine "+p.id(name), err)
	}

	return p.Get(ctx, name)
}

// Delete removes the workspace's Machine and data disk, and keeps its snapshots (LIFE-4).
func (p *Provider) Delete(ctx context.Context, name v1alpha1.Name) error {
	p.changing.Lock()
	defer p.changing.Unlock()
	if _, _, err := p.record(ctx, name); err != nil {
		if !errors.Is(err, v1alpha1.ErrNotFound) {
			return err
		}
		other, err := p.inspect(ctx, name)
		if err != nil || other != nil {
			return err
		}
		// A Delete cut short leaves the disk with no Machine.
		return p.removeDisk(ctx, name)
	}

	return p.remove(ctx, name)
}

// remove removes whatever of the workspace's Machine and disk exists: the caller has checked that
// they are this place's, or made them itself.
func (p *Provider) remove(ctx context.Context, name v1alpha1.Name) error {
	id := p.id(name)
	// A Running Machine is not deleted, and Stop holds in every state.
	if _, err := p.client.StopMachine(ctx, &mvmd.StopMachineRequest{MachineId: id, GracePeriod: durationpb.New(0)}); err != nil && !notFound(err) {
		return translate("stop Machine "+id, err)
	}
	if _, err := p.client.DeleteMachine(ctx, &mvmd.DeleteMachineRequest{MachineId: id}); err != nil && !notFound(err) {
		return translate("delete Machine "+id, err)
	}

	return p.removeDisk(ctx, name)
}

func (p *Provider) removeDisk(ctx context.Context, name v1alpha1.Name) error {
	if _, err := p.client.DeleteDisk(ctx, &mvmd.DeleteDiskRequest{DiskId: p.diskID(name)}); err != nil && !notFound(err) {
		return translate("delete disk "+p.diskID(name), err)
	}

	return nil
}
