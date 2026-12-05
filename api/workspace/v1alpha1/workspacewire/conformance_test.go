package workspacewire_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacewire"
)

// What points TestConformance at a provider of the runner's own (../conformance.md).
const (
	endpointEnv = "WORKSPACE_PROVIDER_ENDPOINT"
	imageEnv    = "WORKSPACE_PROVIDER_IMAGE"
	cpuEnv      = "WORKSPACE_PROVIDER_CPU"
	memoryEnv   = "WORKSPACE_PROVIDER_MEMORY_BYTES"
	diskEnv     = "WORKSPACE_PROVIDER_DISK_BYTES"
)

// referenceImage is the digest reference the suite passes the reference provider, which runs none.
const referenceImage = "registry.example/conformance@sha256:0000000000000000000000000000000000000000000000000000000000000000"

var resources = v1alpha1.Resources{CPU: 1, MemoryBytes: 256 << 20, DiskBytes: 1 << 30}

// TestConformance runs interface 3's suite over the wire: against the provider at
// WORKSPACE_PROVIDER_ENDPOINT where that is set, and otherwise against the reference provider as a
// process of its own, offering every capability and again offering none.
func TestConformance(t *testing.T) {
	if endpoint := os.Getenv(endpointEnv); endpoint != "" {
		image := os.Getenv(imageEnv)
		require.NotEmpty(t, image, "%s names the conformance image as the provider runs it", imageEnv)
		sized := v1alpha1.Resources{
			CPU:         uint32(number(t, cpuEnv, uint64(resources.CPU), 32)),
			MemoryBytes: number(t, memoryEnv, resources.MemoryBytes, 64),
			DiskBytes:   number(t, diskEnv, resources.DiskBytes, 64),
		}
		run(t, endpoint, image, sized)

		return
	}

	binary := filepath.Join(t.TempDir(), "workspace-provider-reference")
	out, err := exec.Command("go", "build", "-o", binary, "../workspacefake/cmd/workspace-provider-reference").CombinedOutput()
	require.NoError(t, err, string(out))
	for _, tc := range []struct {
		name         string
		capabilities string
		want         v1alpha1.Capabilities
	}{
		{"every capability", "snapshot,egress,stdin,labels,public-network", v1alpha1.Capabilities{Snapshot: true, Egress: true, Stdin: true, Labels: true, PublicNetwork: true}},
		{"no capability", "", v1alpha1.Capabilities{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := socket(t)
			provider := exec.Command(binary, "--endpoint", endpoint, "--capabilities", tc.capabilities)
			provider.Stdout, provider.Stderr = os.Stdout, os.Stderr
			require.NoError(t, provider.Start())
			t.Cleanup(func() {
				assert.NoError(t, provider.Process.Signal(os.Interrupt))
				assert.NoError(t, provider.Wait())
			})
			client := connect(t, endpoint)
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				info, err := client.Info(t.Context())
				assert.NoError(c, err)
				assert.Equal(c, workspacewire.Info{Name: "reference", SpecRelease: v1alpha1.SpecRelease, Version: "workspacefake"}, info)
			}, 10*time.Second, 10*time.Millisecond)
			caps, err := client.Capabilities(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, caps)

			run(t, endpoint, referenceImage, resources)
		})
	}
}

func run(t *testing.T, endpoint, image string, sized v1alpha1.Resources) {
	t.Helper()
	conformance.Run(t, conformance.Subject{Provider: connect(t, endpoint), Image: image, Resources: sized})
}

func number(t *testing.T, env string, unset uint64, bits int) uint64 {
	t.Helper()
	value := os.Getenv(env)
	if value == "" {
		return unset
	}
	n, err := strconv.ParseUint(value, 10, bits)
	require.NoError(t, err, env)

	return n
}

// socket returns an endpoint in a directory of its own. Not t.TempDir, whose path can pass the
// length a Unix socket's name may have.
func socket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ws")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })

	return "unix://" + filepath.Join(dir, "p.sock")
}

func connect(t *testing.T, endpoint string) *workspacewire.Client {
	t.Helper()
	conn, err := workspacewire.Connect(endpoint)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })

	return workspacewire.NewClient(conn)
}
