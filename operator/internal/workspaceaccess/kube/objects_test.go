package kube_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	manager "github.com/garamsh/garam-bot/operator/internal/controller"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/kube"
)

// The manager makes each namespace's claim and the place server reads it, so the two name one Lease.
func TestClaimName_IsTheManagersClaimLease(t *testing.T) {
	assert.Equal(t, manager.ClaimLeaseName, kube.ClaimName)
}
