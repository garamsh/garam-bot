package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAdmitRefusesRootAndAUIDNoAccountHas(t *testing.T) {
	const nobodys = 4000000000

	assert.NoError(t, admittable(os.Getuid(), false), "the control: an account's uid")
	assert.ErrorContains(t, admittable(0, false), "uid 0")
	assert.ErrorContains(t, admittable(0, true), "uid 0")
	assert.ErrorContains(t, admittable(nobodys, false), "no account")
	assert.NoError(t, admittable(nobodys, true))
}
