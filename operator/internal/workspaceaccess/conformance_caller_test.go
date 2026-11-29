package workspaceaccess_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/conformance"
)

// connectorCaller binds interface 3's caller suite to the connector: the connector is the caller of its
// Pod provider (ADR 0043), and reads a workspace's phase for the Bot's process, who reads it through
// interface 7. The suite's scripted provider is not the one the harness holds, so the adapter gives the
// harness's provider the phase the suite scripts, and reads the phase the connector then answers.
type connectorCaller struct{ h *harness }

func (c connectorCaller) WorkspacePhase(_ context.Context, p workspace.Provider, name workspace.Name) (workspace.Phase, error) {
	scripted, err := p.Get(context.Background(), name)
	if err != nil {
		return "", err
	}
	c.h.provider.set(func(pr *provider) { pr.answerPhase = scripted.Status.Phase })
	process := c.h.instance(c.h.bot())
	// The acquire creates the workspace, and the read after it is the connector's own read of the provider.
	if a := process.acquire(); a.status != http.StatusOK && a.status != http.StatusAccepted {
		return "", nil
	}
	answer := process.call(http.MethodGet, mainPath, nil)
	var body access.Workspace
	if err := json.Unmarshal([]byte(answer.raw), &body); err != nil {
		return "", err
	}
	return body.Phase, nil
}

// SnapshotPhase is the suite's own reference caller: the connector makes no snapshot call, so the
// second case has no code of the connector to bind to, and it runs here against the reference alone.
func (connectorCaller) SnapshotPhase(ctx context.Context, p workspace.Provider, name workspace.Name) (workspace.SnapshotPhase, error) {
	return conformance.ReferenceCaller{}.SnapshotPhase(ctx, p, name)
}

func TestConnector_KeepsInterface3sCallerSuite(t *testing.T) {
	conformance.RunCaller(t, connectorCaller{h: newHarness(t, options{})})
}
