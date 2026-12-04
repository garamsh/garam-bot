package v1alpha1_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/internal/openapicheck"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

func TestOpenAPI_MatchesTheGoTypes(t *testing.T) {
	c := openapicheck.Load(t, "openapi.yaml")
	c.Struct("Assignment", v1alpha1.Assignment{})
	c.Struct("AssignedBot", v1alpha1.AssignedBot{})
	c.Struct("Report", v1alpha1.Report{})
	c.Struct("Task", v1alpha1.Task{})
	c.Struct("Link", daemon.Link{})
	c.Struct("ErrorBody", v1alpha1.ErrorBody{})
	var codes []string
	for _, code := range v1alpha1.Codes {
		codes = append(codes, string(code))
	}
	c.Enum("Code", codes...)
	c.Operations(
		"GET "+v1alpha1.AssignmentPath,
		"PUT "+v1alpha1.BotsPath+"{name}"+v1alpha1.AvailabilitySuffix,
		"PUT "+v1alpha1.BotsPath+"{name}"+v1alpha1.TasksSegment+"{task}",
	)
	c.Done()
}
