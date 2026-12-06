//go:build e2e

package main

import (
	"context"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
)

// stubModelIssuer is the Pod place's model issuer in the end-to-end suite's place server image, where no
// model gateway runs: the chart's gateway needs an https provider, which a suite without a provider
// cannot give. It exists in the build tag e2e alone, which no release build sets (ADR 0099, ADR 0100),
// so a released place server cannot carry it.
func init() { stubModelIssuer = func() workspaceaccess.ModelIssuer { return stubIssuer{} } }

// stubIssuer issues one fixed token, and names no roots, so the workspace's system roots verify the
// stand-in gateway the suite runs.
type stubIssuer struct{}

func (stubIssuer) Available(context.Context) bool { return true }

func (stubIssuer) ModelToken(context.Context, workspaceaccess.Bot, string) (access.Token, error) {
	return access.Token{Token: "e2e-stub-model-token", ExpiresIn: 3600}, nil
}

func (stubIssuer) Trust(context.Context) (string, error) { return "", nil }
