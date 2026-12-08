package daemon

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestRefuseConnectorLoginOwner holds T-5's connector rule: the uid garam's connector runs as is
// refused as a login owner, and a host without that account refuses nothing (garam-bot#1464).
func TestRefuseConnectorLoginOwner(t *testing.T) {
	was := connectorUIDOf
	t.Cleanup(func() { connectorUIDOf = was })

	connectorUIDOf = func() (int, bool) { return 4242, true }
	assert.ErrorIs(t, RefuseConnectorLoginOwner([]int{1000, 4242}), ErrConnectorOwner)
	assert.NoError(t, RefuseConnectorLoginOwner([]int{1000}))

	connectorUIDOf = func() (int, bool) { return 0, false }
	assert.NoError(t, RefuseConnectorLoginOwner([]int{4242}))
}
