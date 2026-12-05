//go:build conformance

package containerworkspace_test

import (
	"context"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/containerworkspace"
)

// networkPlace is apart from the suite's place, whose workspaces have no network.
const networkPlace = "conformance-net"

func networkProvider(t *testing.T, on bool) *containerworkspace.Provider {
	t.Helper()
	provider, err := containerworkspace.New(containerworkspace.Config{
		Host:          os.Getenv("CONTAINER_WORKSPACE_HOST"),
		Place:         networkPlace,
		HelperImage:   os.Getenv("CONTAINER_WORKSPACE_HELPER_IMAGE"),
		PublicNetwork: on,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Close() })

	return provider
}

// TestPublicNetwork_ReachesTheInternetAndNothingPrivateLinkLocalOrOfTheHost holds ADR 0055 against
// a real engine. It needs a host that reaches the public internet.
func TestPublicNetwork_ReachesTheInternetAndNothingPrivateLinkLocalOrOfTheHost(t *testing.T) {
	engineProvider(t) // skips where no engine is pointed at
	provider := networkProvider(t, true)
	ctx := t.Context()
	const name = v1alpha1.Name("networked")
	// The test's own context has ended by the time a cleanup runs.
	t.Cleanup(func() { _ = provider.Delete(context.Background(), name) })
	spec := v1alpha1.Spec{Image: os.Getenv("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE"), Resources: resources, Ports: []uint16{7}}
	_, _, err := provider.Create(ctx, name, spec)
	require.NoError(t, err)

	// A listener on every address of this host: what the workspace is refused is there to reach.
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	var hostTargets []string
	addresses, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, address := range addresses {
		if v4 := address.(*net.IPNet).IP.To4(); v4 != nil && !v4.IsLoopback() {
			target := net.JoinHostPort(v4.String(), port)
			conn, err := net.DialTimeout("tcp4", target, time.Second)
			require.NoError(t, err, "the control: the host reaches its own listener at %s", target)
			_ = conn.Close()
			hostTargets = append(hostTargets, target)
		}
	}
	require.NotEmpty(t, hostTargets)

	connect := func(args ...string) v1alpha1.ExecResult {
		t.Helper()
		res, err := provider.Exec(ctx, name, v1alpha1.ExecRequest{Command: append([]string{"connect"}, args...)})
		require.NoError(t, err)

		return res
	}
	check := func(stage string) {
		t.Helper()
		for _, target := range []string{"1.1.1.1:443", "one.one.one.one:443", "127.0.0.1:7"} {
			res := connect(target)
			assert.Zero(t, res.ExitCode, "%s: %s is reached: %s", stage, target, res.Stderr)
		}
		private := []string{"169.254.169.254:80", "10.255.255.1:80", "172.16.0.1:80", "192.168.255.254:80", "100.64.0.1:80"}
		for _, target := range append(private, hostTargets...) {
			// Refused by the filter, which answers at once, and not merely unanswered.
			for _, args := range [][]string{{target}, {target, "eth0"}} {
				res := connect(args...)
				assert.Equal(t, int32(1), res.ExitCode, "%s: connect %v", stage, args)
				assert.Contains(t, string(res.Stderr), "no route to host", "%s: connect %v", stage, args)
			}
		}
	}
	check("after Create")

	engine, err := client.New(client.FromEnv)
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close() })
	holder := "garam-" + networkPlace + "-" + string(name) + ".net"
	inspected, err := engine.ContainerInspect(ctx, holder, client.ContainerInspectOptions{})
	require.NoError(t, err)
	endpoint := inspected.Container.NetworkSettings.Networks["garam-"+networkPlace+".net"]
	require.NotNil(t, endpoint)
	// Nothing reaches the workspace's port from the network, though it listens on every address.
	_, err = net.DialTimeout("tcp4", net.JoinHostPort(endpoint.IPAddress.String(), "7"), 2*time.Second)
	assert.Error(t, err, "the workspace's port from the host")

	_, err = provider.Stop(ctx, name, 0)
	require.NoError(t, err)
	_, err = provider.Start(ctx, name)
	require.NoError(t, err)
	check("after Stop and Start")

	_, err = networkProvider(t, false).Start(ctx, name)
	require.ErrorIs(t, err, v1alpha1.ErrConflict, "the place turned the network off")
	assert.NotZero(t, connect("1.1.1.1:443").ExitCode, "the workspace is cut off")

	require.NoError(t, provider.Delete(ctx, name))
	_, err = engine.ContainerInspect(ctx, holder, client.ContainerInspectOptions{})
	assert.Error(t, err, "Delete leaves no holder")
}
