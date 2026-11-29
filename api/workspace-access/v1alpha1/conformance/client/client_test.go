package client_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/workspace-access/v1alpha1/conformance/client"
)

// The reference client passes the client suite: it is the suite's own control.
func TestReferenceClient(t *testing.T) {
	client.Run(t, client.ReferenceClient{})
}
