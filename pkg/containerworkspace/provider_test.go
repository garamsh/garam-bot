package containerworkspace

import (
	"archive/tar"
	"net/netip"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

const (
	digest      = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	helperImage = "registry.example/workspacefile" + digest
)

// provider returns a Provider whose engine is never reached: New does not connect, and every call
// these tests make is refused before it would.
func provider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(Config{Host: "unix:///nonexistent.sock", Place: "test", HelperImage: helperImage})
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })

	return p
}

func spec() v1alpha1.Spec {
	return v1alpha1.Spec{
		Image:     "registry.example/image" + digest,
		Resources: v1alpha1.Resources{CPU: 2, MemoryBytes: 64 << 20, DiskBytes: 1 << 30},
	}
}

func TestNew_RefusesAConfigThatIsNotUsable(t *testing.T) {
	for name, cfg := range map[string]Config{
		"no place":                {HelperImage: helperImage},
		"a place that is no name": {Place: "Not_A_Label", HelperImage: helperImage},
		"a helper without digest": {Place: "test", HelperImage: "registry.example/workspacefile:latest"},
		"no helper":               {Place: "test"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(cfg)
			assert.Error(t, err)
		})
	}
}

func TestCapabilities_ReportsWhatTheEngineCannotDoAsFalse(t *testing.T) {
	caps, err := provider(t).Capabilities(t.Context())

	require.NoError(t, err)
	assert.Equal(t, v1alpha1.Capabilities{Stdin: true, Labels: true}, caps)
}

func TestCapabilities_ReportsThePublicNetworkWhereThePlaceTurnsItOn(t *testing.T) {
	p := provider(t)
	p.cfg.PublicNetwork = true

	caps, err := p.Capabilities(t.Context())

	require.NoError(t, err)
	assert.Equal(t, v1alpha1.Capabilities{Stdin: true, Labels: true, Egress: true, PublicNetwork: true}, caps)
}

func TestCheckEgress_RefusesARuleOutsideThePlacesRule(t *testing.T) {
	p := provider(t)
	for name, tc := range map[string]struct {
		prefix  netip.Prefix
		refused bool
	}{
		"a public prefix":         {netip.MustParsePrefix("93.184.216.0/24"), false},
		"a private prefix":        {netip.MustParsePrefix("10.0.0.0/8"), true},
		"link-local":              {netip.MustParsePrefix("169.254.0.0/16"), true},
		"carrier-grade nat":       {netip.MustParsePrefix("100.64.0.0/10"), true},
		"a prefix that spans one": {netip.MustParsePrefix("10.0.0.0/7"), true},
		"an IPv6 prefix":          {netip.MustParsePrefix("2001:db8::/32"), true},
	} {
		t.Run(name, func(t *testing.T) {
			err := p.checkEgress([]v1alpha1.EgressRule{{Prefix: tc.prefix, Protocol: v1alpha1.ProtocolTCP}})
			if tc.refused {
				assert.ErrorIs(t, err, v1alpha1.ErrInvalid)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestCreate_RefusesWhatItCannotKeepWithoutReachingTheEngine(t *testing.T) {
	withEgress := spec()
	withEgress.Egress = []v1alpha1.EgressRule{{Prefix: netip.MustParsePrefix("10.0.0.0/8"), Protocol: v1alpha1.ProtocolTCP}}
	fromSnapshot := spec()
	fromSnapshot.FromSnapshot = "snap"
	ownLabel := spec()
	ownLabel.Labels = map[string]string{labelWorkspace: "other"}
	for name, tc := range map[string]struct {
		name v1alpha1.Name
		spec v1alpha1.Spec
		want error
	}{
		"an egress rule":       {"ws", withEgress, v1alpha1.ErrUnsupported},
		"a snapshot":           {"ws", fromSnapshot, v1alpha1.ErrUnsupported},
		"the provider's label": {"ws", ownLabel, v1alpha1.ErrInvalid},
		"a name that is none":  {"Not_A_Label", spec(), v1alpha1.ErrInvalid},
		"a spec that is none":  {"ws", v1alpha1.Spec{}, v1alpha1.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := provider(t).Create(t.Context(), tc.name, tc.spec)
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

func TestCreate_RefusesARuleOutsideThePlacesRuleWhereTheNetworkIsOn(t *testing.T) {
	p := provider(t)
	p.cfg.PublicNetwork = true
	s := spec()
	s.Egress = []v1alpha1.EgressRule{{Prefix: netip.MustParsePrefix("10.0.0.0/8"), Protocol: v1alpha1.ProtocolTCP}}

	_, _, err := p.Create(t.Context(), "ws", s)

	assert.ErrorIs(t, err, v1alpha1.ErrInvalid, "the provider refuses a rule it cannot honour, rather than widen it")
}

func TestSnapshots_AreRefusedOrAbsent(t *testing.T) {
	p := provider(t)

	_, _, err := p.Snapshot(t.Context(), "snap", "ws")
	assert.ErrorIs(t, err, v1alpha1.ErrUnsupported)
	_, err = p.GetSnapshot(t.Context(), "snap")
	assert.ErrorIs(t, err, v1alpha1.ErrNotFound)
	assert.NoError(t, p.DeleteSnapshot(t.Context(), "snap"))
}

func TestRootUser(t *testing.T) {
	for user, want := range map[string]bool{
		"":            true,
		"0":           true,
		"root":        true,
		"0:0":         true,
		"root:wheel":  true,
		"65532":       false,
		"65532:65532": false,
		"nonroot":     false,
	} {
		assert.Equal(t, want, rootUser(user), "user %q", user)
	}
}

func TestContainerFor_IsolatesTheWorkspaceAndRecordsItsSpec(t *testing.T) {
	p := provider(t)
	s := spec()
	s.Env = map[string]string{"B": "2", "A": "1"}
	s.Labels = map[string]string{"owner": "me"}

	config, host, err := p.containerFor("ws", s, container.NetworkMode("none"))
	require.NoError(t, err)

	assert.Equal(t, s.Image, config.Image)
	assert.Equal(t, []string{"A=1", "B=2"}, config.Env)
	assert.Equal(t, container.NetworkMode("none"), host.NetworkMode, "the network mode it was given")
	assert.Equal(t, []string{"ALL"}, host.CapDrop)
	assert.Equal(t, []string{"no-new-privileges"}, host.SecurityOpt)
	assert.Equal(t, int64(64<<20), host.Memory)
	assert.Equal(t, host.Memory, host.MemorySwap, "no swap")
	assert.Equal(t, int64(2_000_000_000), host.NanoCPUs)
	assert.Equal(t, container.RestartPolicyUnlessStopped, host.RestartPolicy.Name)
	assert.Equal(t, []mount.Mount{
		{Type: mount.TypeVolume, Source: "garam-test-ws-data", Target: v1alpha1.DataPath},
		{Type: mount.TypeVolume, Source: "garam-test-ws-helper", Target: helperDir, ReadOnly: true},
	}, host.Mounts)
	assert.Equal(t, "me", config.Labels["owner"])
	assert.Equal(t, "test", config.Labels[labelPlace])
	assert.Equal(t, "ws", config.Labels[labelWorkspace])

	held, err := specOf(container.InspectResponse{Config: config})
	require.NoError(t, err)
	assert.True(t, v1alpha1.SameSpec(s, held), "the spec the container records is the one it was made from")
}

func TestOurs_AContainerOfAnotherPlaceOrNameIsNotOurs(t *testing.T) {
	p := provider(t)
	c := func(place, name string) container.InspectResponse {
		return container.InspectResponse{Config: &container.Config{Labels: map[string]string{labelPlace: place, labelWorkspace: name}}}
	}

	assert.True(t, p.ours(c("test", "ws"), "ws"))
	assert.False(t, p.ours(c("other", "ws"), "ws"))
	assert.False(t, p.ours(c("test", "other"), "ws"))
	assert.False(t, p.ours(container.InspectResponse{}, "ws"), "a container with no config")
}

func TestStatusOf(t *testing.T) {
	for name, tc := range map[string]struct {
		state *container.State
		want  v1alpha1.Phase
	}{
		"no state":            {nil, v1alpha1.PhaseUnknown},
		"running":             {&container.State{Status: container.StateRunning}, v1alpha1.PhaseRunning},
		"created":             {&container.State{Status: container.StateCreated}, v1alpha1.PhasePending},
		"restarting":          {&container.State{Status: container.StateRestarting, ExitCode: 1}, v1alpha1.PhasePending},
		"paused":              {&container.State{Status: container.StatePaused}, v1alpha1.PhaseUnknown},
		"removing":            {&container.State{Status: container.StateRemoving}, v1alpha1.PhaseStopping},
		"exited":              {&container.State{Status: container.StateExited}, v1alpha1.PhaseStopped},
		"exited at its start": {&container.State{Status: container.StateExited, ExitCode: 127, Error: "exec not found"}, v1alpha1.PhaseFailed},
		"killed for memory":   {&container.State{Status: container.StateExited, OOMKilled: true}, v1alpha1.PhaseFailed},
		"dead":                {&container.State{Status: container.StateDead}, v1alpha1.PhaseFailed},
		"a state not known":   {&container.State{Status: "hibernating"}, v1alpha1.PhaseUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			got := statusOf(tc.state)

			assert.Equal(t, tc.want, got.Phase)
			if tc.want == v1alpha1.PhaseFailed || tc.want == v1alpha1.PhaseUnknown || tc.want == v1alpha1.PhasePending {
				assert.NotEmpty(t, got.Reason)
			}
		})
	}
}

func TestWorkspaceOf_AnswersEnvAsRedacted(t *testing.T) {
	s := spec()
	s.Env = map[string]string{"TOKEN": "secret"}

	ws := workspaceOf("ws", s, container.InspectResponse{State: &container.State{Status: container.StateRunning}})

	assert.Equal(t, map[string]string{"TOKEN": v1alpha1.Redacted}, ws.Spec.Env)
	assert.Equal(t, "secret", s.Env["TOKEN"], "the spec the caller holds is not changed")
}

func TestDataDirArchive_HoldsTheDataDirectoryOpenToEveryUser(t *testing.T) {
	archive, err := dataDirArchive()
	require.NoError(t, err)

	header, err := tar.NewReader(archive).Next()
	require.NoError(t, err)
	assert.Equal(t, "workspace/", header.Name)
	assert.Equal(t, int64(0o777), header.Mode)
}
