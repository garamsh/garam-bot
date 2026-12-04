package v1alpha1_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

func TestCheckReport_REP1(t *testing.T) {
	since := "2026-11-29T10:00:00Z"
	for label, ok := range map[string]v1alpha1.Report{
		"available":                {Available: true, Reason: "Available", Since: since, ObservedGeneration: 2},
		"not available":            {Reason: "WaitingForWorkspace", Since: since, Message: "the workspace is pending"},
		"a reason a release added": {Reason: "Draining", Since: since},
		"an offset since":          {Reason: "Failed", Since: "2026-11-29T19:00:00+09:00"},
		"a message of 1 KiB":       {Reason: "Failed", Since: since, Message: strings.Repeat("m", v1alpha1.MaxMessageBytes)},
	} {
		assert.NoError(t, v1alpha1.CheckReport(ok), label)
	}
	for label, bad := range map[string]v1alpha1.Report{
		"no reason":                       {Since: since},
		"a reason not in a reason's form": {Reason: "waiting for workspace", Since: since},
		"a reason starting with a digit":  {Reason: "1Failed", Since: since},
		"available with another reason":   {Available: true, Reason: "Failed", Since: since},
		"not available, reason Available": {Reason: "Available", Since: since},
		"no since":                        {Reason: "Failed"},
		"a since not RFC 3339":            {Reason: "Failed", Since: "2026-11-29 10:00:00"},
		"a zero since":                    {Reason: "Failed", Since: "0001-01-01T00:00:00Z"},
		"a negative observedGeneration":   {Reason: "Failed", Since: since, ObservedGeneration: -1},
		"a message over 1 KiB":            {Reason: "Failed", Since: since, Message: strings.Repeat("m", v1alpha1.MaxMessageBytes+1)},
	} {
		assert.Error(t, v1alpha1.CheckReport(bad), label)
	}
}
