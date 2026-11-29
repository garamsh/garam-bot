package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	registry = "486152169996.dkr.ecr.ap-northeast-2.amazonaws.com/"
	// manager and connector are two images' repositories.
	manager   = registry + "garam-bot/operator-manager"
	connector = registry + "garam-bot/operator-connector"
	// workflows is the prefix GITHUB_WORKFLOW_REF carries for every workflow of this repository.
	workflows = "garamsh/garam-bot/.github/workflows/"
	// releaseRun is GITHUB_WORKFLOW_REF in operator-release.yml's run for the tag operator/v0.1.0-dev.5.
	releaseRun = workflows + "operator-release.yml@refs/tags/operator/v0.1.0-dev.5"
)

// releaseRunFor is GITHUB_WORKFLOW_REF in operator-release.yml's run for the git tag operator/v<version>.
func releaseRunFor(version string) string {
	return workflows + "operator-release.yml@refs/tags/operator/v" + version
}

func TestCheck_AcceptsEachReleaseFormOnlyInTheReleaseWorkflowsRunForThatVersion(t *testing.T) {
	for _, version := range []string{"0.1.0-dev.5", "0.1.0-dev.12", "0.1.0-rc.1", "0.1.0"} {
		for _, repository := range []string{manager, connector} {
			verdict, err := check(repository+":"+version, releaseRunFor(version))
			require.NoError(t, err, version)
			assert.Contains(t, verdict, "a release")

			// Control: the same reference outside the release run is refused, so the run is what
			// accepted it.
			_, err = check(repository+":"+version, "")
			assert.Error(t, err, version)
		}
	}

	// Controls: each refuses because one thing the release rule asks for is missing.
	refused := map[string]struct{ ref, workflowRef string }{
		"outside GitHub Actions": {manager + ":0.1.0-dev.5", ""},
		"another workflow": {
			manager + ":0.1.0-dev.5", workflows + "operator-checks.yml@refs/tags/operator/v0.1.0-dev.5",
		},
		"the runtime's release": {manager + ":0.1.0-dev.5", workflows + "release.yml@refs/tags/v0.1.0-dev.5"},
		"a branch's run":        {manager + ":0.1.0-dev.5", workflows + "operator-release.yml@refs/heads/main"},
		"another version's run": {manager + ":0.1.0-dev.6", releaseRun},
		"a release's run":       {manager + ":0.1.0", releaseRun},
		"a prefix of the run":   {manager + ":0.1.0-dev.5", releaseRunFor("0.1.0-dev.55")},
	}
	for name, c := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := check(c.ref, c.workflowRef)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "garam-bot/operator-manager:<12-hex commit hash> instead")
			assert.Contains(t, err.Error(), "ADR 0078")
		})
	}
}

func TestCheck_RefusesTagsNearTheReleaseFormsEvenInTheirOwnRun(t *testing.T) {
	for _, version := range []string{
		"1.2.3", "0.2.0", "0.1.1", "0.1.0-dev.0", "0.1.0-dev.01", "0.1.0-rc.0", "0.1.0-rc",
		"0.1.0-beta.1", "0.1.0-dev.1-x", "0.1.0-dev",
	} {
		_, err := check(manager+":"+version, releaseRunFor(version))
		require.Error(t, err, version)
		assert.Contains(t, err.Error(), "ADR 0081", version)
	}

	// Control: the accepted form beside them is accepted in the identical setup.
	_, err := check(manager+":0.1.0-dev.1", releaseRunFor("0.1.0-dev.1"))
	assert.NoError(t, err)
}

func TestCheck_AcceptsADevelopmentImageOnlyUnderItsTwelveHexHashAlone(t *testing.T) {
	for _, repository := range []string{manager, connector} {
		verdict, err := check(repository+":abc123def456", "")
		require.NoError(t, err)
		assert.Contains(t, verdict, "a development image")
	}

	// Controls: each is one edit away from the tag accepted above.
	refused := map[string]string{
		"a dev- tag":      connector + ":dev-abc123def456",
		"a non-hex digit": connector + ":abc123def45g",
		"eleven digits":   connector + ":abc123def45",
		"thirteen digits": connector + ":abc123def4567",
		"upper case":      connector + ":ABC123DEF456",
		"a moving tag":    connector + ":latest",
		"a v in front":    connector + ":v0.1.0-dev.5",
		"no tag":          connector,
	}
	for name, ref := range refused {
		t.Run(name, func(t *testing.T) {
			_, err := check(ref, "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "garam-bot/operator-connector:<12-hex commit hash> instead")
			assert.Contains(t, err.Error(), "ADR 0078")
		})
	}
}

func TestCheck_ARefusedDevelopmentTagStaysRefusedInAReleaseRun(t *testing.T) {
	_, err := check(manager+":dev-abc123def456", releaseRun)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ADR 0078")

	// Control: the same run accepts its own version.
	_, err = check(manager+":0.1.0-dev.5", releaseRun)
	assert.NoError(t, err)
}

func TestCheck_AppliesNoRuleOutsideThePublishingRepository(t *testing.T) {
	// Tags the rule refuses: the scaffold's defaults, a repository whose name only starts with the
	// prefix, the old repositories, garam-bot's images that are not the operator's, and another
	// project's repositories.
	for _, ref := range []string{
		"controller:latest",
		"control:latest",
		registry + "garam-bot/operatormanager:dev-1",
		registry + "garam-agent-operator/manager:dev-1",
		registry + "garam-bot/runtime:dev-1",
		registry + "garam-bot:0.1.0",
		registry + "garam/test:0.1.0-dev.5",
		registry + "garam-dev/garam-test:dev-1",
	} {
		verdict, err := check(ref, "")
		require.NoError(t, err, ref)
		assert.Contains(t, verdict, "no rule applies", ref)
	}

	// Control: the same tags under the prefix are refused, so the path is what exempted them.
	for _, tag := range []string{"latest", "dev-1", "0.1.0-dev.5"} {
		_, err := check(manager+":"+tag, "")
		assert.Error(t, err, tag)
	}
}

func TestRun_ReportsTheVerdictAndExitsByIt(t *testing.T) {
	var out, errOut bytes.Buffer
	assert.Equal(t, 1, run([]string{manager + ":0.1.0-rc.1"}, "", &out, &errOut))
	assert.Contains(t, errOut.String(), "ADR 0078")
	assert.Empty(t, out.String())

	out.Reset()
	errOut.Reset()
	assert.Equal(t, 0, run([]string{manager + ":abc123def456"}, "", &out, &errOut))
	assert.Contains(t, out.String(), "a development image")
	assert.Empty(t, errOut.String())

	assert.Equal(t, 1, run(nil, "", &out, &errOut))
}
