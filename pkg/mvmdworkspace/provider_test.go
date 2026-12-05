package mvmdworkspace

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/conformance"
)

// The suite runs with file writes on, over a fake that makes directories as mvmd#854 does. The
// shipped provider refuses them: TestWriteFile_RefusedUntilMvmdWritesSafely.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Subject{
		Provider:  newTestProvider(t, newFake(), "test"),
		Image:     "registry.test/conformance@sha256:" + strings.Repeat("a", 64),
		Resources: v1alpha1.Resources{CPU: 1, MemoryBytes: 256 << 20, DiskBytes: 64 << 20},
		Timeout:   5 * time.Second,
	})
}

func testSpec() v1alpha1.Spec {
	return v1alpha1.Spec{
		Image:     "registry.test/agent@sha256:" + strings.Repeat("b", 64),
		Resources: v1alpha1.Resources{CPU: 2, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
	}
}

func TestWriteFile_RefusedUntilMvmdWritesSafely(t *testing.T) {
	p := newProvider(Config{Place: "test", Gateway: gateway, RootDiskBytes: 1 << 30}, newFake())
	_, _, err := p.Create(t.Context(), "ws", testSpec())
	require.NoError(t, err)

	err = p.WriteFile(t.Context(), "ws", "/workspace/a", []byte("x"))
	assert.ErrorIs(t, err, v1alpha1.ErrUnsupported)
	_, err = p.ReadFile(t.Context(), "ws", "/workspace/a")
	assert.ErrorIs(t, err, v1alpha1.ErrFileNotFound, "nothing was written")
}

func TestCreate_MachineAsksForWhatTheSpecSays(t *testing.T) {
	f := newFake()
	p := newTestProvider(t, f, "test")
	spec := testSpec()
	spec.Env = map[string]string{"B": "2", "A": "1"}
	spec.Ports = []uint16{7700}
	spec.Egress = []v1alpha1.EgressRule{{Prefix: netip.MustParsePrefix("192.0.2.0/24"), Protocol: v1alpha1.ProtocolUDP, Ports: []v1alpha1.PortRange{{First: 53, Last: 54}}}}
	_, _, err := p.Create(t.Context(), "ws", spec)
	require.NoError(t, err)

	got := f.machines["test.ws"].request
	assert.Equal(t, "sha256:"+strings.Repeat("b", 64), got.GetImageDigest())
	assert.Empty(t, got.GetUser(), "the image's user")
	assert.Equal(t, "/workspace", got.GetDisks()[0].GetMountPath())
	require.Len(t, got.GetEnv(), 2)
	assert.Equal(t, "A", got.GetEnv()[0].GetName())
	assert.Equal(t, "1", got.GetEnv()[0].GetValue())
	egress := got.GetNetworkPolicy().GetEgress()
	require.Len(t, egress, 1)
	assert.Equal(t, "192.0.2.0/24", egress[0].GetPrefix())
	assert.Equal(t, mvmd.Protocol_PROTOCOL_UDP, egress[0].GetProtocol())
	assert.Equal(t, uint32(54), egress[0].GetPorts()[0].GetLast())
	ingress := got.GetNetworkPolicy().GetIngress()
	require.Len(t, ingress, 1)
	assert.Equal(t, "10.200.0.1/32", ingress[0].GetPrefix())
	assert.Equal(t, uint32(7700), ingress[0].GetPorts()[0].GetFirst())
	assert.Equal(t, uint32(7700), ingress[0].GetPorts()[0].GetLast())

	_, _, err = p.Create(t.Context(), "closed", testSpec())
	require.NoError(t, err)
	assert.Empty(t, f.machines["test.closed"].request.GetNetworkPolicy().GetIngress(), "a spec with no port admits nothing")
}

func TestCreate_RefusesASpecAMachineCannotRecord(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "larger than the annotations", env: map[string]string{"BIG": strings.Repeat("v", annotationLimit)}},
		{name: "a value that is not UTF-8", env: map[string]string{"A": "\xff"}},
		{name: "a value with NUL", env: map[string]string{"A": "a\x00b"}},
		{name: "a name that is not UTF-8", env: map[string]string{"\xff": "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			p := newTestProvider(t, f, "test")
			spec := testSpec()
			spec.Env = tt.env

			_, _, err := p.Create(t.Context(), "ws", spec)
			assert.ErrorIs(t, err, v1alpha1.ErrInvalid)
			assert.Zero(t, f.pulls, "refused before mvmd was asked to make anything")

			spec.Env = map[string]string{"A": strings.Repeat("v", annotationLimit/2)}
			_, _, err = p.Create(t.Context(), "ws", spec)
			assert.NoError(t, err, "control")
		})
	}
}

func TestCreate_LeavesNothingWhenTheStartFails(t *testing.T) {
	f := newFake()
	p := newTestProvider(t, f, "test")
	f.startFails = true

	_, created, err := p.Create(t.Context(), "ws", testSpec())
	require.Error(t, err)
	assert.False(t, created)
	assert.Empty(t, f.machines)
	assert.Empty(t, f.disks)
}

func TestPlaces_DoNotSeeEachOthersWorkspaces(t *testing.T) {
	f := newFake()
	mine, theirs := newTestProvider(t, f, "mine"), newTestProvider(t, f, "theirs")
	_, _, err := theirs.Create(t.Context(), "ws", testSpec())
	require.NoError(t, err)

	_, err = mine.Get(t.Context(), "ws")
	assert.ErrorIs(t, err, v1alpha1.ErrNotFound)
	list, err := mine.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, list)
	require.NoError(t, mine.Delete(t.Context(), "ws"))
	_, err = theirs.Get(t.Context(), "ws")
	assert.NoError(t, err, "control: it is there for its own place")
}

func TestMachineAnotherCreatorMadeUnderAWorkspacesID(t *testing.T) {
	f := newFake()
	p := newTestProvider(t, f, "test")
	_, _, err := p.Create(t.Context(), "ws", testSpec())
	require.NoError(t, err)
	f.machines["test.ws"].request.Annotations = nil

	_, err = p.Get(t.Context(), "ws")
	assert.ErrorIs(t, err, v1alpha1.ErrNotFound)
	_, _, err = p.Create(t.Context(), "ws", testSpec())
	assert.ErrorIs(t, err, v1alpha1.ErrConflict)
	require.NoError(t, p.Delete(t.Context(), "ws"))
	assert.Contains(t, f.machines, "test.ws", "Delete leaves what it did not make")
}

func TestStatusOf(t *testing.T) {
	tests := []struct {
		state  mvmd.MachineState
		reason string
		want   v1alpha1.Phase
	}{
		{mvmd.MachineState_MACHINE_STATE_CREATED, "", v1alpha1.PhasePending},
		{mvmd.MachineState_MACHINE_STATE_RUNNING, "", v1alpha1.PhaseRunning},
		{mvmd.MachineState_MACHINE_STATE_STOPPED, "", v1alpha1.PhaseStopped},
		{mvmd.MachineState_MACHINE_STATE_STOPPED, "the VMM ended", v1alpha1.PhaseFailed},
		{mvmd.MachineState_MACHINE_STATE_FAULTED, "", v1alpha1.PhaseFailed},
		{mvmd.MachineState_MACHINE_STATE_PAUSED, "", v1alpha1.PhaseUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.state.String()+tt.reason, func(t *testing.T) {
			got := statusOf(&mvmd.Machine{State: tt.state, LastFailureReason: tt.reason})
			assert.Equal(t, tt.want, got.Phase)
		})
	}
}

func TestKeepDeadline_RenewsUntilItsContextEnds(t *testing.T) {
	f := newFake()
	p := newTestProvider(t, f, "test")
	ctx, cancel := context.WithCancel(t.Context())
	go p.keepDeadline(ctx, time.Millisecond)

	require.Eventually(t, func() bool { n, _ := f.renewals(); return n >= 3 }, 5*time.Second, time.Millisecond)
	_, length := f.renewals()
	assert.Equal(t, deadlineLength, length)
	cancel()
	<-p.done
}

func TestConfigCheck_RefusesAConfigWithoutWhatItNeeds(t *testing.T) {
	good := Config{Place: "test", Gateway: gateway, RootDiskBytes: 1}
	require.NoError(t, good.check(), "control")
	for name, cfg := range map[string]Config{
		"place":     {Place: "A.b", Gateway: gateway, RootDiskBytes: 1},
		"gateway":   {Place: "test", RootDiskBytes: 1},
		"root disk": {Place: "test", Gateway: gateway},
	} {
		assert.Error(t, cfg.check(), name)
	}
}
