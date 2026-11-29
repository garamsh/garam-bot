//go:build conformance

package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/cluster-connection/v1alpha1/conformance/internal/wire"
)

const reportsPath = wire.ReportsPath

// report is a Report observed at, carrying outcomes and objects (REP-1).
func report(observedAt time.Time, outcomes, objects []map[string]any) map[string]any {
	if outcomes == nil {
		outcomes = []map[string]any{}
	}
	if objects == nil {
		objects = []map[string]any{}
	}
	return map[string]any{
		"observedAt": observedAt.UTC().Format(time.RFC3339Nano),
		"connector": map[string]any{"version": "conformance", "mode": "apply", "namespaces": []string{"bots"},
			"claimedElsewhere": []string{}},
		"declarations": outcomes,
		"objects":      objects,
	}
}

func emptyReport() map[string]any { return report(time.Now(), nil, nil) }

func outcome(id string) map[string]any {
	return map[string]any{"id": id, "generation": 1, "outcome": "applied"}
}

func garamObject(cluster, name, id string) map[string]any {
	return map[string]any{
		"apiVersion": "bot.garam.sh/v1alpha1", "kind": "Bot", "namespace": "bots", "name": name, "uid": "uid-" + name,
		"owner": "garam", "generation": 1, "cluster": cluster, "declarationId": id, "orphaned": false,
		"status": map[string]any{},
	}
}

func clusterObject(apiVersion, kind, name string) map[string]any {
	return map[string]any{
		"apiVersion": apiVersion, "kind": kind, "namespace": "bots", "name": name, "uid": "uid-" + name,
		"owner": "cluster", "generation": 1, "spec": bot(name)["spec"], "status": map[string]any{},
	}
}

// latest is the fixture's latest report of cluster, nil where none is kept.
func latest(t *testing.T, cluster string) map[string]any {
	t.Helper()
	got := target.Fix(t, "latest-report", cluster)
	kept, _ := got["report"].(map[string]any)
	return kept
}

func names(t *testing.T, kept map[string]any, member, key string) []string {
	t.Helper()
	require.NotNil(t, kept, "no report is kept")
	items, _ := kept[member].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		object, _ := item.(map[string]any)
		name, _ := object[key].(string)
		out = append(out, name)
	}
	return out
}

func acceptsReport(t *testing.T) {
	record, bearer := target.Connect(t)
	id := target.MustDeclare(t, record.Cluster, "", bot("a"))

	got := target.Post(t, reportsPath, bearer, report(time.Now(),
		[]map[string]any{outcome(id)},
		[]map[string]any{garamObject(record.Cluster, "a", id), clusterObject("bot.garam.sh/v1alpha1", "Bot", "made-here")}))

	assert.Equal(t, http.StatusNoContent, got.Status, string(got.Body))
	kept := latest(t, record.Cluster)
	assert.Equal(t, []string{id}, names(t, kept, "declarations", "id"))
	assert.ElementsMatch(t, []string{"a", "made-here"}, names(t, kept, "objects", "name"))
}

// keepsLastReceived requires the report accepted last to be kept, whatever its observedAt, so that a
// replacement Pod whose clock is behind is not ignored.
func keepsLastReceived(t *testing.T) {
	record, bearer := target.Connect(t)
	now := time.Now()
	post := func(at time.Time, name string) int {
		return target.Post(t, reportsPath, bearer,
			report(at, nil, []map[string]any{clusterObject("bot.garam.sh/v1alpha1", "Bot", name)})).Status
	}
	require.Equal(t, http.StatusNoContent, post(now, "first"))

	behind := post(now.Add(-time.Hour), "behind")

	assert.Equal(t, http.StatusNoContent, behind)
	assert.Equal(t, []string{"behind"}, names(t, latest(t, record.Cluster), "objects", "name"),
		"REP-5: the report accepted last is kept, whatever its observedAt")
}

// acceptsDegradedReport requires a degraded report (REP-6) to be accepted and its count kept, and one that
// carries both objectsOmitted and an object, or a count under 1, to be refused.
func acceptsDegradedReport(t *testing.T) {
	record, bearer := target.Connect(t)
	post := func(omitted int, objects ...map[string]any) wire.Answer {
		body := report(time.Now(), nil, objects)
		body["objectsOmitted"] = omitted
		return target.Post(t, reportsPath, bearer, body)
	}

	taken := post(3)
	withObject := post(3, clusterObject("bot.garam.sh/v1alpha1", "Bot", "named"))
	none := post(0)

	assert.Equal(t, http.StatusNoContent, taken.Status, string(taken.Body))
	assert.EqualValues(t, 3, latest(t, record.Cluster)["objectsOmitted"], "REP-6: the count is kept")
	assert.Equal(t, http.StatusBadRequest, withObject.Status, "REP-6: objectsOmitted with an object")
	assert.Equal(t, http.StatusBadRequest, none.Status, "REP-6: objectsOmitted under 1")
}

// recordsLastContact allows the server's clock to stand up to a minute from the suite's.
func recordsLastContact(t *testing.T) {
	record, bearer := target.Connect(t)
	before := time.Now()

	require.Equal(t, http.StatusOK, target.Poll(t, bearer, "", 0).Status)

	got := target.Fix(t, "latest-report", record.Cluster)
	contact, err := time.Parse(time.RFC3339Nano, stringOf(got["lastContactAt"]))
	require.NoError(t, err, "REP-5: lastContactAt after an authenticated request: %v", got)
	assert.WithinRange(t, contact, before.Add(-time.Minute), time.Now().Add(time.Minute))
}

// refusedReports requires each report object to be refused as REP-7 says, and, as a control, the same
// report carrying a declared kind to be taken.
func refusedReports(t *testing.T, objects map[string]map[string]any) {
	t.Helper()
	record, bearer := target.Connect(t)
	for name, object := range objects {
		t.Run(name, func(t *testing.T) {
			got := target.Post(t, reportsPath, bearer, report(time.Now(), nil, []map[string]any{object}))

			assert.Equal(t, http.StatusBadRequest, got.Status, string(got.Body))
			assert.Equal(t, "invalid_request", got.ErrorCode(t))
		})
	}
	assert.Nil(t, latest(t, record.Cluster), "no refused report is kept")
	assert.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, report(time.Now(), nil,
		[]map[string]any{clusterObject("bot.garam.sh/v1alpha1", "Bot", "declared")})).Status, "control: a declared kind")
}

func refusesSecretKind(t *testing.T) {
	refusedReports(t, map[string]map[string]any{
		"Secret":    clusterObject("v1", "Secret", "creds"),
		"ConfigMap": clusterObject("v1", "ConfigMap", "settings"),
	})
}

func refusesUndeclaredReportKind(t *testing.T) {
	refusedReports(t, map[string]map[string]any{
		"Deployment":                       clusterObject("apps/v1", "Deployment", "app"),
		"a declared kind in another group": clusterObject("example.com/v1alpha1", "Bot", "lookalike"),
	})
}

func ignoresForeignDeclarationID(t *testing.T) {
	record, bearer := target.Connect(t)
	other, _ := target.Connect(t)
	own := target.MustDeclare(t, record.Cluster, "", bot("own"))
	foreign := target.MustDeclare(t, other.Cluster, "", bot("foreign"))

	got := target.Post(t, reportsPath, bearer, report(time.Now(),
		[]map[string]any{outcome(own), outcome(foreign), outcome("never-declared")},
		[]map[string]any{garamObject(record.Cluster, "own", own), garamObject(record.Cluster, "foreign", foreign),
			garamObject(record.Cluster, "none", "never-declared")}))

	require.Equal(t, http.StatusNoContent, got.Status, string(got.Body))
	kept := latest(t, record.Cluster)
	assert.Equal(t, []string{own}, names(t, kept, "declarations", "id"), "REP-8")
	assert.Equal(t, []string{"own"}, names(t, kept, "objects", "name"), "REP-8")
	assert.Nil(t, latest(t, other.Cluster), "REP-8: nothing is recorded on the record the foreign id is placed on")
}

func specIsNeverADeclaration(t *testing.T) {
	record, bearer := target.Connect(t)
	object := clusterObject("bot.garam.sh/v1alpha1", "Bot", "by-kubectl")
	object["spec"] = bot("injected")

	require.Equal(t, http.StatusNoContent,
		target.Post(t, reportsPath, bearer, report(time.Now(), nil, []map[string]any{object})).Status)

	for _, page := range target.FullSet(t, bearer) {
		assert.Empty(t, page.Changes, "REP-9: a reported spec places no declaration")
	}
	assert.Equal(t, []string{"by-kubectl"}, names(t, latest(t, record.Cluster), "objects", "name"),
		"control: the report was kept")
}

// withContactInterval is a report whose connector member carries contactInterval (REP-11).
func withContactInterval(interval any) map[string]any {
	r := emptyReport()
	r["connector"].(map[string]any)["contactInterval"] = interval
	return r
}

func keepsContactInterval(t *testing.T) {
	for _, interval := range []int{30, 300} {
		t.Run(fmt.Sprint(interval), func(t *testing.T) {
			record, bearer := target.Connect(t)

			got := target.Post(t, reportsPath, bearer, withContactInterval(interval))

			assert.Equal(t, http.StatusNoContent, got.Status, string(got.Body))
			connector, _ := latest(t, record.Cluster)["connector"].(map[string]any)
			assert.EqualValues(t, interval, connector["contactInterval"], "REP-11: the member is kept")
		})
	}
}

func refusesContactIntervalOutOfRange(t *testing.T) {
	record, bearer := target.Connect(t)
	for _, interval := range []any{29, 301, 0, -30, 30.5, "60"} {
		t.Run(fmt.Sprint(interval), func(t *testing.T) {
			got := target.Post(t, reportsPath, bearer, withContactInterval(interval))

			assert.Equal(t, http.StatusBadRequest, got.Status, string(got.Body))
			assert.Equal(t, "invalid_request", got.ErrorCode(t))
		})
	}
	assert.Nil(t, latest(t, record.Cluster), "no refused report is kept")
	assert.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, withContactInterval(60)).Status,
		"control: a whole number of seconds in range")
}

// orphanOf is a garam-owned object reported as an orphan of declaration id.
func orphanOf(cluster, name, id string) map[string]any {
	object := garamObject(cluster, name, id)
	object["orphaned"] = true
	return object
}

func resendsTombstoneForOrphan(t *testing.T) {
	record, bearer := target.Connect(t)
	id := target.MustDeclare(t, record.Cluster, "", bot("a"))
	target.Fix(t, "tombstone", id)
	cursor := lastCursor(target.FullSet(t, bearer))

	require.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, report(time.Now(), nil,
		[]map[string]any{orphanOf(record.Cluster, "a", id)})).Status)
	got := target.Poll(t, bearer, cursor, 0).Page(t)

	assert.Equal(t, []string{"delete:" + id}, got.Ops(), "DECL-16: the tombstone again, for the orphan of a deleted declaration")
	if assert.Len(t, got.Changes, 1) {
		assert.Empty(t, got.Changes[0].Object, "DECL-2: a delete carries no object")
	}
	require.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, report(time.Now().Add(time.Second), nil,
		[]map[string]any{orphanOf(record.Cluster, "a", id)})).Status)
	assert.Equal(t, []string{"delete:" + id}, target.Poll(t, bearer, got.Cursor, 0).Page(t).Ops(),
		"DECL-16: each accepted report asks again")
}

func resendsNoTombstoneForOrphanNeverDeleted(t *testing.T) {
	record, bearer := target.Connect(t)
	other, _ := target.Connect(t)
	live := target.MustDeclare(t, record.Cluster, "", bot("live"))
	deleted := target.MustDeclare(t, record.Cluster, "", bot("deleted"))
	target.Fix(t, "tombstone", deleted)
	theirs := target.MustDeclare(t, other.Cluster, "", bot("theirs"))
	target.Fix(t, "tombstone", theirs)
	cursor := lastCursor(target.FullSet(t, bearer))
	now := time.Now()

	require.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, report(now, nil, []map[string]any{
		orphanOf(record.Cluster, "live", live), orphanOf(record.Cluster, "never-placed", "decl-never-placed"),
		orphanOf(record.Cluster, "theirs", theirs), garamObject(record.Cluster, "deleted", deleted),
	})).Status)
	got := target.Poll(t, bearer, cursor, 0).Page(t)

	assert.Empty(t, got.Changes, "DECL-16: no tombstone for a live declaration, one never placed, another record's, or an object not orphaned")
	require.Equal(t, http.StatusNoContent, target.Post(t, reportsPath, bearer, report(now.Add(time.Second), nil,
		[]map[string]any{orphanOf(record.Cluster, "deleted", deleted)})).Status)
	assert.Equal(t, []string{"delete:" + deleted}, target.Poll(t, bearer, cursor, 0).Page(t).Ops(),
		"control: the orphan of a deleted declaration")
}
