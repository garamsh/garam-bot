package reference_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/cluster-connection/v1alpha1/reference"
)

// report is a report observed at, carrying outcomes and objects.
func report(observedAt time.Time, outcomes, objects []map[string]any) map[string]any {
	if outcomes == nil {
		outcomes = []map[string]any{}
	}
	if objects == nil {
		objects = []map[string]any{}
	}
	return map[string]any{
		"observedAt":   observedAt.Format(time.RFC3339Nano),
		"connector":    map[string]any{"version": "test", "mode": "apply", "namespaces": []string{"bots"}},
		"declarations": outcomes,
		"objects":      objects,
	}
}

func outcome(id string) map[string]any {
	return map[string]any{"id": id, "generation": 1, "outcome": "applied"}
}

func garamObject(name, id string) map[string]any {
	return map[string]any{
		"apiVersion": "bot.garam.sh/v1alpha1", "kind": "Bot", "namespace": "bots", "name": name, "uid": name,
		"owner": "garam", "generation": 1, "declarationId": id, "orphaned": false, "status": map[string]any{},
	}
}

func clusterObject(kind, name string) map[string]any {
	return map[string]any{
		"apiVersion": "bot.garam.sh/v1alpha1", "kind": kind, "namespace": "bots", "name": name, "uid": name,
		"owner": "cluster", "generation": 1, "spec": map[string]any{"replicas": 1}, "status": map[string]any{},
	}
}

// latest is the fixture's latest report of grn.
func (h *harness) latest(grn reference.GRN) map[string]any {
	h.t.Helper()
	got := h.fix("latest-report", reference.FixtureRequest{Cluster: grn})
	rep, _ := got["report"].(map[string]any)
	return rep
}

func names(t *testing.T, rep map[string]any, member, key string) []string {
	t.Helper()
	require.NotNil(t, rep, "no report is kept")
	items := rep[member].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.(map[string]any)[key].(string))
	}
	return out
}

func TestReport_AcceptsReport(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	id := h.declare(grn, "", bot("a"))

	got := h.post(repPath, bearer, report(h.clock.Now(), []map[string]any{outcome(id)},
		[]map[string]any{garamObject("a", id), clusterObject("Bot", "mine")}))

	assert.Equal(t, http.StatusNoContent, got.status, string(got.body))
	rep := h.latest(grn)
	assert.Equal(t, []string{id}, names(t, rep, "declarations", "id"))
	assert.Equal(t, []string{"a", "mine"}, names(t, rep, "objects", "name"))
}

func TestReport_KeepsTheLastReceivedWhateverItsObservedAt(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	now := h.clock.Now()
	require.Equal(t, http.StatusNoContent,
		h.post(repPath, bearer, report(now, nil, []map[string]any{clusterObject("Bot", "first")})).status)

	behind := h.post(repPath, bearer, report(now.Add(-time.Hour), nil, []map[string]any{clusterObject("Bot", "behind")}))

	assert.Equal(t, http.StatusNoContent, behind.status)
	assert.Equal(t, []string{"behind"}, names(t, h.latest(grn), "objects", "name"),
		"REP-5: a replacement whose clock is behind is kept, and observedAt orders nothing")
}

func TestReport_AcceptsADegradedReportAndRefusesOneThatCarriesObjects(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	degraded := func(omitted int, objects ...map[string]any) answer {
		body := report(h.clock.Now(), nil, objects)
		body["objectsOmitted"] = omitted
		return h.post(repPath, bearer, body)
	}

	taken := degraded(3)
	withObject := degraded(3, clusterObject("Bot", "named"))
	none := degraded(0)

	assert.Equal(t, http.StatusNoContent, taken.status)
	assert.EqualValues(t, 3, h.latest(grn)["objectsOmitted"], "REP-6: the count is kept")
	assert.Equal(t, http.StatusBadRequest, withObject.status, "REP-6: objectsOmitted with an object is refused")
	assert.Equal(t, http.StatusBadRequest, none.status, "REP-6: objectsOmitted is 1 or more")
}

func TestReport_RecordsLastContact(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	assert.Nil(t, h.fix("latest-report", reference.FixtureRequest{Cluster: grn})["lastContactAt"],
		"an exchange alone is no contact on a protocol route")

	h.clock.advance(time.Minute)
	h.poll(bearer, "", 0)
	h.clock.advance(time.Minute)
	h.poll("not-a-token", "", 0)

	got := h.fix("latest-report", reference.FixtureRequest{Cluster: grn})
	assert.Equal(t, h.clock.Now().Add(-time.Minute).Format(time.RFC3339Nano), got["lastContactAt"],
		"the authenticated poll is recorded and the refused one is not")
}

func TestReport_RefusesObjectsOfKindsNotDeclared(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	lookalike := clusterObject("Bot", "refused")
	lookalike["apiVersion"] = "example.com/v1alpha1"
	refused := map[string]map[string]any{"Secret": clusterObject("Secret", "refused"),
		"ConfigMap": clusterObject("ConfigMap", "refused"), "Deployment": clusterObject("Deployment", "refused"),
		"a declared kind of another group": lookalike}
	for name, object := range refused {
		t.Run(name, func(t *testing.T) {
			got := h.post(repPath, bearer, report(h.clock.Now(), nil,
				[]map[string]any{clusterObject("Bot", "fine"), object}))

			assert.Equal(t, http.StatusBadRequest, got.status)
			assert.Equal(t, "invalid_request", got.errorCode(t))
			assert.Nil(t, h.latest(grn), "nothing of the refused report is kept")
		})
	}
	assert.Equal(t, http.StatusNoContent,
		h.post(repPath, bearer, report(h.clock.Now(), nil, []map[string]any{clusterObject("Bot", "fine")})).status,
		"control: the same report without the refused object is accepted")
}

func TestReport_IgnoresForeignDeclarationID(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	_, otherRecord := h.mint()
	own := h.declare(grn, "", bot("own"))
	foreign := h.declare(otherRecord, "", bot("foreign"))

	got := h.post(repPath, bearer, report(h.clock.Now(),
		[]map[string]any{outcome(own), outcome(foreign), outcome("never-declared")},
		[]map[string]any{garamObject("own", own), garamObject("foreign", foreign), garamObject("none", "never-declared")}))

	require.Equal(t, http.StatusNoContent, got.status, string(got.body))
	rep := h.latest(grn)
	assert.Equal(t, []string{own}, names(t, rep, "declarations", "id"))
	assert.Equal(t, []string{"own"}, names(t, rep, "objects", "name"))
	assert.Nil(t, h.latest(otherRecord), "nothing is recorded on the record the foreign id is placed on")
}

func TestReport_SpecIsNeverADeclaration(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	object := clusterObject("Bot", "by-kubectl")
	object["spec"] = bot("injected")

	require.Equal(t, http.StatusNoContent,
		h.post(repPath, bearer, report(h.clock.Now(), nil, []map[string]any{object})).status)

	assert.Empty(t, h.poll(bearer, "", 0).page(t).Changes)
	assert.Equal(t, []string{"by-kubectl"}, names(t, h.latest(grn), "objects", "name"))
}

func TestReport_RefusesBodyOver4MiB(t *testing.T) {
	h := newHarness(t)
	_, bearer := h.connected()
	object := clusterObject("Bot", "big")
	object["status"] = map[string]any{"message": strings.Repeat("x", 4<<20)}

	got := h.post(repPath, bearer, report(h.clock.Now(), nil, []map[string]any{object}))

	assert.Equal(t, http.StatusRequestEntityTooLarge, got.status)
	assert.Equal(t, "report_too_large", got.errorCode(t))
}

// orphan is a garam-owned object reported as an orphan of declaration id.
func orphan(name, id string) map[string]any {
	object := garamObject(name, id)
	object["orphaned"] = true
	return object
}

func TestReport_WritesATombstoneAgainForAnOrphanOfADeletedDeclaration(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	a := h.declare(grn, "", bot("a"))
	h.fix("tombstone", reference.FixtureRequest{ID: a})
	cursor := h.poll(bearer, "", 0).page(t).Cursor

	got := h.post(repPath, bearer, report(h.clock.Now(), nil, []map[string]any{orphan("a", a), orphan("a-too", a)}))
	require.Equal(t, http.StatusNoContent, got.status, string(got.body))
	first := h.poll(bearer, cursor, 0).page(t)

	require.Len(t, first.Changes, 1, "DECL-16: once per identifier, not once per object")
	assert.Equal(t, "delete", first.Changes[0].Op)
	assert.Equal(t, a, first.Changes[0].ID)
	assert.EqualValues(t, 3, first.Changes[0].Generation, "past the generation of the tombstone it sends again")
	h.clock.advance(time.Second)
	require.Equal(t, http.StatusNoContent,
		h.post(repPath, bearer, report(h.clock.Now(), nil, []map[string]any{orphan("a", a)})).status)
	assert.Equal(t, []string{"delete:" + a}, h.poll(bearer, first.Cursor, 0).page(t).ids(),
		"DECL-16: each accepted report asks again")
}

func TestReport_WritesNoTombstoneForAnOrphanNobodyAskedToDelete(t *testing.T) {
	h := newHarness(t)
	grn, bearer := h.connected()
	live := h.declare(grn, "", bot("live"))
	deleted := h.declare(grn, "", bot("deleted"))
	h.fix("tombstone", reference.FixtureRequest{ID: deleted})
	_, otherRecord := h.mint()
	foreign := h.declare(otherRecord, "", bot("theirs"))
	h.fix("tombstone", reference.FixtureRequest{ID: foreign})
	cursor := h.poll(bearer, "", 0).page(t).Cursor
	now := h.clock.Now()
	require.Equal(t, http.StatusNoContent, h.post(repPath, bearer, report(now, nil,
		[]map[string]any{orphan("live", live), orphan("never-placed", "decl-never"), orphan("theirs", foreign),
			garamObject("deleted", deleted)})).status)

	got := h.poll(bearer, cursor, 0).page(t)

	assert.Empty(t, got.Changes, "DECL-16: a live declaration, one never placed, another record's, one not orphaned")
	require.Equal(t, http.StatusNoContent, h.post(repPath, bearer, report(now.Add(time.Second), nil,
		[]map[string]any{orphan("deleted", deleted)})).status)
	assert.Equal(t, []string{"delete:" + deleted}, h.poll(bearer, cursor, 0).page(t).ids(),
		"control: the deleted one's orphan, reported by a later report")
}
