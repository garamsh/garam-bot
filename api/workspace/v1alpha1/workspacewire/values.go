package workspacewire

import (
	"fmt"
	"math"
	"net/netip"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// maxChunk is the most data one message carries (WIRE-5).
const maxChunk = 1 << 20

// chunks calls send with data in pieces of at most maxChunk, and not at all when data is empty.
func chunks(data []byte, send func([]byte) error) error {
	for len(data) > 0 {
		n := min(len(data), maxChunk)
		if err := send(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}

	return nil
}

func port(p uint32) (uint16, error) {
	if p > math.MaxUint16 {
		return 0, fmt.Errorf("%w: port %d is above 65535", v1alpha1.ErrInvalid, p)
	}

	return uint16(p), nil
}

func specMessage(s v1alpha1.Spec) *Spec {
	m := &Spec{
		Image: s.Image,
		Resources: &Resources{
			Cpu: s.Resources.CPU, MemoryBytes: s.Resources.MemoryBytes, DiskBytes: s.Resources.DiskBytes,
		},
		Env:          s.Env,
		FromSnapshot: string(s.FromSnapshot),
		Labels:       s.Labels,
	}
	for _, p := range s.Ports {
		m.Ports = append(m.Ports, uint32(p))
	}
	for _, r := range s.Egress {
		rule := &EgressRule{Prefix: r.Prefix.String(), Protocol: string(r.Protocol)}
		for _, p := range r.Ports {
			rule.Ports = append(rule.Ports, &PortRange{First: uint32(p.First), Last: uint32(p.Last)})
		}
		m.Egress = append(m.Egress, rule)
	}

	return m
}

// specValue parses m, and returns ErrInvalid for a port or a prefix the Go type cannot hold
// (WIRE-4). Every other rule is the implementation's to apply.
func specValue(m *Spec) (v1alpha1.Spec, error) {
	s := v1alpha1.Spec{
		Image: m.GetImage(),
		Resources: v1alpha1.Resources{
			CPU:         m.GetResources().GetCpu(),
			MemoryBytes: m.GetResources().GetMemoryBytes(),
			DiskBytes:   m.GetResources().GetDiskBytes(),
		},
		Env:          m.GetEnv(),
		FromSnapshot: v1alpha1.Name(m.GetFromSnapshot()),
		Labels:       m.GetLabels(),
	}
	for _, p := range m.GetPorts() {
		value, err := port(p)
		if err != nil {
			return v1alpha1.Spec{}, err
		}
		s.Ports = append(s.Ports, value)
	}
	for _, r := range m.GetEgress() {
		prefix, err := netip.ParsePrefix(r.GetPrefix())
		if err != nil {
			return v1alpha1.Spec{}, fmt.Errorf("%w: egress prefix %q: %v", v1alpha1.ErrInvalid, r.GetPrefix(), err)
		}
		rule := v1alpha1.EgressRule{Prefix: prefix, Protocol: v1alpha1.Protocol(r.GetProtocol())}
		for _, p := range r.GetPorts() {
			first, err := port(p.GetFirst())
			if err != nil {
				return v1alpha1.Spec{}, err
			}
			last, err := port(p.GetLast())
			if err != nil {
				return v1alpha1.Spec{}, err
			}
			rule.Ports = append(rule.Ports, v1alpha1.PortRange{First: first, Last: last})
		}
		s.Egress = append(s.Egress, rule)
	}

	return s, nil
}

func workspaceMessage(w v1alpha1.Workspace) *Workspace {
	return &Workspace{
		Name:   string(w.Name),
		Spec:   specMessage(w.Spec),
		Status: &Status{Phase: string(w.Status.Phase), Reason: w.Status.Reason},
	}
}

func workspaceValue(m *Workspace) (v1alpha1.Workspace, error) {
	spec, err := specValue(m.GetSpec())
	if err != nil {
		// What a provider answered is its failure, not a refusal of the caller's request.
		return v1alpha1.Workspace{}, fmt.Errorf("workspace provider answered a workspace %q that does not parse: %v", m.GetName(), err)
	}

	return v1alpha1.Workspace{
		Name:   v1alpha1.Name(m.GetName()),
		Spec:   spec,
		Status: v1alpha1.Status{Phase: v1alpha1.Phase(m.GetStatus().GetPhase()), Reason: m.GetStatus().GetReason()},
	}, nil
}

func snapshotMessage(s v1alpha1.Snapshot) *VolumeSnapshot {
	return &VolumeSnapshot{
		Name: string(s.Name), Workspace: string(s.Workspace), DiskBytes: s.DiskBytes,
		Phase: string(s.Phase), Reason: s.Reason,
	}
}

func snapshotValue(m *VolumeSnapshot) v1alpha1.Snapshot {
	return v1alpha1.Snapshot{
		Name: v1alpha1.Name(m.GetName()), Workspace: v1alpha1.Name(m.GetWorkspace()), DiskBytes: m.GetDiskBytes(),
		Phase: v1alpha1.SnapshotPhase(m.GetPhase()), Reason: m.GetReason(),
	}
}
