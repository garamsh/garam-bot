//go:build conformance

package containerworkspace_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/pkg/containerworkspace"
)

var resources = v1alpha1.Resources{CPU: 1, MemoryBytes: 64 << 20, DiskBytes: 64 << 20}

// engineProvider returns a Provider of the engine `make test-containerworkspace` points the run
// at, with the two images it builds and pushes by digest. The engine is the host's own, or the one
// CONTAINER_WORKSPACE_HOST names.
func engineProvider(t *testing.T) *containerworkspace.Provider {
	t.Helper()
	if os.Getenv("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE") == "" {
		t.Skip("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE is not set: run make test-containerworkspace")
	}
	provider, err := containerworkspace.New(containerworkspace.Config{
		Host:        os.Getenv("CONTAINER_WORKSPACE_HOST"),
		Place:       "conformance",
		HelperImage: os.Getenv("CONTAINER_WORKSPACE_HELPER_IMAGE"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Close() })

	return provider
}

// TestConformance runs interface 3's suite against a real engine.
func TestConformance(t *testing.T) {
	conformance.Run(t, conformance.Subject{
		Provider:  engineProvider(t),
		Image:     os.Getenv("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE"),
		Resources: resources,
		Timeout:   3 * time.Minute,
	})
}

// TestCreate_RefusesAnImageThatRunsAsRoot holds what the suite's non-root image cannot: a workspace
// never runs as root, and the refusal leaves nothing behind.
func TestCreate_RefusesAnImageThatRunsAsRoot(t *testing.T) {
	provider := engineProvider(t)
	root := os.Getenv("CONTAINER_WORKSPACE_ROOT_IMAGE")
	require.NotEmpty(t, root, "CONTAINER_WORKSPACE_ROOT_IMAGE is the digest of an image that runs as root")

	_, _, err := provider.Create(t.Context(), "root-image", v1alpha1.Spec{Image: root, Resources: resources})

	require.ErrorIs(t, err, v1alpha1.ErrInvalid)
	_, err = provider.Get(t.Context(), "root-image")
	require.ErrorIs(t, err, v1alpha1.ErrNotFound)
}
