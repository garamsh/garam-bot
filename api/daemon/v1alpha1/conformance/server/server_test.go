//go:build conformance

// Package server is conformance.md's server suite. It reaches the daemon under test only through the
// API's socket and the fixture command CONFORMANCE_FIXTURE names.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// The environment a run is given.
const (
	EnvSocket  = "CONFORMANCE_SOCKET"
	EnvFixture = "CONFORMANCE_FIXTURE"
)

var (
	socket  string
	fixture []string
)

func TestMain(m *testing.M) {
	socket = os.Getenv(EnvSocket)
	fixture = strings.Fields(os.Getenv(EnvFixture))
	if socket == "" || len(fixture) == 0 {
		fmt.Fprintf(os.Stderr, "%s and %s name the daemon under test\n", EnvSocket, EnvFixture)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func TestServer(t *testing.T) {
	t.Run("server/transport/the-socket-is-its-accounts-alone", transportSocketModes)
	t.Run("server/transport/refuses-a-peer-not-admitted", transportRefusesPeer)
	t.Run("server/transport/ignores-unknown-members", transportIgnoresUnknownMembers)
	t.Run("server/transport/reads-a-body-to-1-mib", transportBodyLimit)
	t.Run("server/transport/answers-an-error-with-its-code", transportErrorShape)
	t.Run("server/versions/discovery-names-v1alpha1", versionsDiscovery)
	t.Run("server/place/answers-the-place", placeAnswers)
	t.Run("server/objects/put-creates-then-replaces", objectsPutCreatesThenReplaces)
	t.Run("server/objects/lists-sorted-by-kind-then-name", objectsListSorted)
	t.Run("server/objects/refuses-a-body-the-path-does-not-name", objectsRefusesPathMismatch)
	t.Run("server/objects/admits-as-interface-1-does", objectsAdmission)
	t.Run("server/objects/refuses-an-owner-not-bound", objectsRefusesUnknownBinding)
	t.Run("server/objects/refuses-a-change-of-owner", objectsRefusesOwnerChange)
	t.Run("server/objects/a-files-object-is-read-only", objectsFileReadOnly)
	t.Run("server/objects/holds-preconditions", objectsPreconditions)
	t.Run("server/objects/delete-clears-the-stop-flag", objectsDelete)
	t.Run("server/stop/stops-and-starts-a-bot", stopStopsAndStarts)
	t.Run("server/stop/the-flag-outlives-a-put", stopFlagOutlivesPut)
	t.Run("server/stop/now-ends-the-current-task", since020(stopNowEndsTask))
	t.Run("server/stop/after-current-waits-for-the-task", since020(stopAfterCurrentWaits))
	t.Run("server/stop/after-current-is-cancelled-by-start", since020(stopAfterCurrentCancelled))
	t.Run("server/stop/after-current-completes-at-once-with-no-task", since020(stopAfterCurrentIdle))
	t.Run("server/stop/refuses-an-unknown-mode", since020(stopRefusesMode))
	t.Run("server/activity/records-the-current-and-finished-tasks", since020(activityRecords))
	t.Run("server/activity/keeps-24-hours", since020(activityExpires))
	t.Run("server/activity/keeps-200", since020(activityBounded))
	t.Run("server/activity/is-dropped-by-a-restart-which-completes-a-pending-stop", since020(activityRestart))
	t.Run("server/workspaces/answers-the-places-workspaces", workspacesRead)
	t.Run("server/bindings/put-creates-then-replaces", bindingsPut)
	t.Run("server/bindings/a-files-binding-is-read-only", bindingsFileReadOnly)
	t.Run("server/bindings/refuses-to-delete-one-in-use", bindingsRefusesDeleteInUse)
	t.Run("server/registrations/never-answers-the-token-but-to-a-claim", registrationsNoToken)
	t.Run("server/registrations/answers-one-claim", registrationsOneClaim)
	t.Run("server/registrations/takes-a-report-of-a-claimed-one", registrationsReport)
	t.Run("server/credentials/a-credential-verifies-against-the-jwks", credentialsVerify)
	t.Run("server/watch/state-holds-every-resource", watchState)
	t.Run("server/watch/answers-a-change-at-once", watchAnswersAtOnce)
	t.Run("server/watch/holds-a-request-until-a-change", watchHolds)
	t.Run("server/watch/coalesces-changes", watchCoalesces)
	t.Run("server/watch/refuses-a-wait-out-of-range", watchRefusesWait)
	t.Run("server/watch/holds-16-requests-at-once", watchHolds16)
	t.Run("server/restart/expires-cursors-keys-and-registrations", restartExpires)
	t.Run("server/logins/answers-each-login", since040(loginsAnswerEach))
	t.Run("server/logins/reports-what-the-harness-check-finds", since040(loginsReportTheCheck))
	t.Run("server/logins/a-session-answers-a-url-then-takes-the-code", since040(loginsSessionSignsIn))
	t.Run("server/logins/refuses-a-second-session-until-the-first-ends", since040(loginsRefuseASecondSession))
	t.Run("server/logins/takes-one-code-of-the-current-session", since040(loginsTakeOneCode))
	t.Run("server/logins/a-refused-code-fails-the-session-and-leaves-the-login", since040(loginsRefusedCodeFails))
	t.Run("server/logins/never-answers-the-code", since040(loginsNeverAnswerTheCode))
	t.Run("server/logins/answers-an-https-url-alone", since040(loginsAnswerHTTPSAlone))
	t.Run("server/logins/a-restart-drops-the-session-and-keeps-the-login", since040(loginsRestartDropsTheSession))
	t.Run("server/logins/are-the-place-owners-alone", since040(loginsAreTheOwnersAlone))
	t.Run("server/objects/report-each-bots-auth-kind", since040(objectsReportTheAuthKind))
}

// answer is one answer of the daemon.
type answer struct {
	status int
	raw    string
	code   string
	header http.Header
	closed bool
}

// unmarshal decodes the answer's body into v.
func (a answer) unmarshal(t *testing.T, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(a.raw), v), a.raw)
}

func clientOf(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

// do sends one request to the socket at path, each header a "Name: value" pair.
func do(t *testing.T, path, method, target string, body []byte, headers ...string) answer {
	t.Helper()
	request, err := http.NewRequest(method, "http://localhost"+target, bytes.NewReader(body))
	require.NoError(t, err)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		request.Header.Set(name, value)
	}
	response, err := clientOf(path).Do(request)
	require.NoError(t, err, "%s %s", method, target)
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	a := answer{status: response.StatusCode, raw: string(data), header: response.Header, closed: response.Close}
	if response.StatusCode >= 400 {
		var e v1alpha1.Error
		if json.Unmarshal(data, &e) == nil {
			a.code = e.Error
		}
	}
	return a
}

// api sends one request to the API under test, at a path below its prefix.
func api(t *testing.T, method, path string, body []byte, headers ...string) answer {
	t.Helper()
	return do(t, socket, method, v1alpha1.Prefix+path, body, headers...)
}

func run(t *testing.T, args ...string) []byte {
	t.Helper()
	command := exec.Command(fixture[0], append(append([]string(nil), fixture[1:]...), args...)...) //nolint:gosec
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	require.NoError(t, err, "fixture %v: %s", args, stderr.String())
	return out
}

// runFile writes v to a file as JSON, or data as it is, and runs the fixture with the file last.
func runFile(t *testing.T, v any, args ...string) {
	t.Helper()
	data, ok := v.([]byte)
	if !ok {
		var err error
		data, err = json.Marshal(v)
		require.NoError(t, err)
	}
	file := filepath.Join(t.TempDir(), "file.json")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	run(t, append(args, file)...)
}

var names atomic.Int32

// unique is a DNS label no other test names.
func unique(prefix string) string { return fmt.Sprintf("%s-%d", prefix, names.Add(1)) }

// bot is a Bot in interface 1's file form, owned by owner where owner is not empty.
func bot(name, owner, role string, extra ...string) []byte {
	return botHarness(name, owner, role, "claude-code", extra...)
}

// botHarness is bot with the harness named, so a test can place a Bot the place keeps no login for.
func botHarness(name, owner, role, harness string, extra ...string) []byte {
	labels := ""
	if owner != "" {
		labels = fmt.Sprintf(`,"labels":{%q:%q}`, "bot.garam.sh/managed-by", owner)
	}
	return []byte(fmt.Sprintf(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q%s},`+
		`"spec":{"persona":{"role":%q},"agent":{"harness":%q}}%s}`, name, labels, role, harness, strings.Join(extra, "")))
}

// binding is a binding's body.
func binding(name string) []byte {
	data, err := json.Marshal(v1alpha1.Binding{Name: name, BotTokenURL: "https://controller.example/token", Trust: "-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"})
	if err != nil {
		panic(err)
	}
	return data
}

// putBinding places an API binding, and answers its name.
func putBinding(t *testing.T) string {
	t.Helper()
	name := unique("controller")
	put := api(t, http.MethodPut, "/bindings/"+name, binding(name))
	require.Equal(t, http.StatusCreated, put.status, put.raw)
	return name
}

// putBot places an API Bot, and answers its entry.
func putBot(t *testing.T, name, owner string) v1alpha1.Entry {
	t.Helper()
	put := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, owner, "Game Lead"))
	require.Equal(t, http.StatusCreated, put.status, put.raw)
	var entry v1alpha1.Entry
	put.unmarshal(t, &entry)
	return entry
}

// fileObject is the part of an entry's object the suite reads.
type fileObject struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name       string `json:"name"`
		Namespace  string `json:"namespace"`
		Generation int64  `json:"generation"`
	} `json:"metadata"`
	Spec   json.RawMessage `json:"spec"`
	Status struct {
		ObservedGeneration int64 `json:"observedGeneration"`
		Conditions         []struct {
			Type, Status, Reason, Message string
		} `json:"conditions"`
	} `json:"status"`
}

func objectOf(t *testing.T, entry v1alpha1.Entry) fileObject {
	t.Helper()
	var o fileObject
	require.NoError(t, json.Unmarshal(entry.Object, &o), string(entry.Object))
	return o
}

// available is a Bot's Available condition's reason and message, and false where it has none.
func available(t *testing.T, entry v1alpha1.Entry) (string, string, string, bool) {
	t.Helper()
	for _, c := range objectOf(t, entry).Status.Conditions {
		if c.Type == v1alpha1.ConditionAvailable {
			return c.Status, c.Reason, c.Message, true
		}
	}
	return "", "", "", false
}

func getEntry(t *testing.T, kind, name string) v1alpha1.Entry {
	t.Helper()
	got := api(t, http.MethodGet, "/objects/"+kind+"/"+name, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var entry v1alpha1.Entry
	got.unmarshal(t, &entry)
	return entry
}

func place(t *testing.T) v1alpha1.Place {
	t.Helper()
	got := api(t, http.MethodGet, "/place", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var p v1alpha1.Place
	got.unmarshal(t, &p)
	return p
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func transportSocketModes(t *testing.T) {
	info, err := os.Lstat(socket)
	require.NoError(t, err)
	assert.Equal(t, os.ModeSocket, info.Mode().Type(), "the path is a socket")
	assert.Contains(t, []os.FileMode{0o600, 0o660}, info.Mode().Perm(), "the socket's mode is 0600 or 0660 (T-3)")
	dir, err := os.Stat(filepath.Dir(socket))
	require.NoError(t, err)
	assert.Zero(t, dir.Mode().Perm()&0o022, "no other account may write the socket's directory (T-3): %v", dir.Mode().Perm())
	assert.Zero(t, dir.Mode().Perm()&0o001, "no account outside the daemon's and its group may enter the directory (T-3): %v", dir.Mode().Perm())
	// Control: the socket answers.
	assert.Equal(t, http.StatusOK, do(t, socket, http.MethodGet, v1alpha1.VersionsPath, nil).status)
}

func transportRefusesPeer(t *testing.T) {
	var denied struct {
		Socket string `json:"socket"`
	}
	require.NoError(t, json.Unmarshal(run(t, "denied-socket"), &denied))
	name := unique("refused")
	refused := do(t, denied.Socket, http.MethodPut, v1alpha1.Prefix+"/objects/Bot/"+name, bot(name, "", "Game Lead"))
	assert.Equal(t, http.StatusForbidden, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.ErrForbiddenPeer, refused.code)
	assert.True(t, refused.closed, "the daemon closes the connection of a peer it refuses (T-4)")
	assert.Equal(t, http.StatusNotFound, api(t, http.MethodGet, "/objects/Bot/"+name, nil).status,
		"the daemon does not act on a refused peer's request (T-4)")
	// Control: the same request from an admitted peer is acted on.
	putBot(t, name, "")
}

func transportIgnoresUnknownMembers(t *testing.T) {
	taken := api(t, http.MethodPost, "/registrations", []byte(`{"controller":"x","token":"t","aMemberOfALaterRelease":{"a":1}}`))
	assert.Equal(t, http.StatusCreated, taken.status, "a member the daemon does not know is ignored (T-6): %s", taken.raw)
	// Control: the same body without it is taken alike.
	assert.Equal(t, http.StatusCreated, api(t, http.MethodPost, "/registrations", []byte(`{"controller":"x","token":"t"}`)).status)
}

func transportBodyLimit(t *testing.T) {
	name := unique("controller")
	body := binding(name)
	whole := append(body, bytes.Repeat([]byte(" "), v1alpha1.MaxBody-len(body))...)
	taken := api(t, http.MethodPut, "/bindings/"+name, whole)
	assert.Equal(t, http.StatusCreated, taken.status, "a body of 1 MiB is read whole (T-7): %s", taken.raw)
	over := api(t, http.MethodPut, "/bindings/"+name, append(whole, ' '))
	if over.status == http.StatusRequestEntityTooLarge {
		assert.Equal(t, v1alpha1.ErrRequestTooLarge, over.code, "a body over 1 MiB is refused 413 request_too_large (T-7)")
	} else {
		assert.Equal(t, http.StatusOK, over.status, "a body over 1 MiB is refused 413, or taken: %s", over.raw)
	}
}

func transportErrorShape(t *testing.T) {
	missing := api(t, http.MethodGet, "/objects/Bot/"+unique("missing"), nil)
	assert.Equal(t, http.StatusNotFound, missing.status)
	var e v1alpha1.Error
	missing.unmarshal(t, &e)
	assert.Equal(t, v1alpha1.ErrNotFound, e.Error, "an error carries its code (T-8)")
	assert.NotEmpty(t, e.Message, "an error carries a message (T-8)")
	noPath := api(t, http.MethodGet, "/no-such-path", nil)
	assert.Equal(t, http.StatusNotFound, noPath.status, "a path outside this version is 404")
	assert.Equal(t, v1alpha1.ErrNotFound, noPath.code)
}

func versionsDiscovery(t *testing.T) {
	got := do(t, socket, http.MethodGet, v1alpha1.VersionsPath, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var versions v1alpha1.Versions
	got.unmarshal(t, &versions)
	var served *v1alpha1.ServedVersion
	for i, v := range versions.Versions {
		if v.Version == v1alpha1.Version {
			served = &versions.Versions[i]
		}
	}
	require.NotNil(t, served, "discovery names v1alpha1 (VER-2): %s", got.raw)
	assert.Regexp(t, `^0\.\d+\.\d+$`, served.SpecRelease, "v1alpha1's specRelease is a release of it (VER-1)")
	assert.NotEmpty(t, versions.Daemon.Version, "discovery names the daemon's build (VER-2)")
	assert.NotEmpty(t, versions.Declaration.Versions, "discovery names interface 1's versions the daemon reads (VER-2)")
}

func placeAnswers(t *testing.T) {
	p := place(t)
	assert.Regexp(t, uuid, p.ID, "the place's id is a UUID (PLACE-1)")
	assert.NotEmpty(t, p.Kind)
	assert.NotEmpty(t, p.Namespace)
	assert.NotNil(t, p.Providers, "providers is a list (PLACE-1)")
	assert.NotEmpty(t, p.Host.State)
	assert.False(t, p.Host.Since.IsZero(), "host.since is a time (PLACE-1)")
	if p.Host.State == v1alpha1.HostRunning {
		assert.Regexp(t, uuid, p.Host.Instance, "a running host child's instance is a UUID (PLACE-1)")
	}
	assert.Equal(t, p.ID, place(t).ID, "the place's id is kept")
}

func objectsPutCreatesThenReplaces(t *testing.T) {
	name := unique("mira")
	created := putBot(t, name, "")
	o := objectOf(t, created)
	assert.Equal(t, v1alpha1.OriginAPI, created.Origin, "OBJ-1")
	assert.Equal(t, v1alpha1.OwnerCluster, created.Owner, "an object without a managed-by marker is the cluster's (OBJ-1)")
	assert.NotEmpty(t, created.Revision)
	assert.Equal(t, place(t).Namespace, o.Metadata.Namespace, "the object carries the place's namespace (OBJ-1)")
	assert.Equal(t, int64(1), o.Metadata.Generation)

	replaced := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"))
	require.Equal(t, http.StatusOK, replaced.status, "a PUT of an existing object replaces it (OBJ-2): %s", replaced.raw)
	var entry v1alpha1.Entry
	replaced.unmarshal(t, &entry)
	assert.NotEqual(t, created.Revision, entry.Revision, "the revision changes with the entry (OBJ-1)")
	assert.Greater(t, objectOf(t, entry).Metadata.Generation, o.Metadata.Generation, "a change of spec moves the generation")
	assert.Contains(t, string(objectOf(t, getEntry(t, "Bot", name)).Spec), "Art Director", "a read answers what was put")
}

func objectsListSorted(t *testing.T) {
	second, first := unique("zz-sorted"), unique("aa-sorted")
	putBot(t, second, "")
	putBot(t, first, "")
	got := api(t, http.MethodGet, "/objects", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var list v1alpha1.List[v1alpha1.Entry]
	got.unmarshal(t, &list)
	var keys []string
	for _, entry := range list.Items {
		o := objectOf(t, entry)
		keys = append(keys, o.Kind+"/"+o.Metadata.Name)
	}
	assert.IsIncreasing(t, keys, "a list is sorted by kind and then name (OBJ-1)")
	assert.Contains(t, keys, "Bot/"+first)
	bots := api(t, http.MethodGet, "/objects/Bot", nil)
	require.Equal(t, http.StatusOK, bots.status)
	assert.Contains(t, bots.raw, `"`+second+`"`, "a list of one kind holds its objects")
}

func objectsRefusesPathMismatch(t *testing.T) {
	name := unique("mira")
	refused := api(t, http.MethodPut, "/objects/Bot/"+unique("other"), bot(name, "", "Game Lead"))
	assert.Equal(t, http.StatusBadRequest, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.ErrInvalidRequest, refused.code, "{name} must equal metadata.name (OBJ-2)")
	refused = api(t, http.MethodPut, "/objects/Workspace/"+name, bot(name, "", "Game Lead"))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, refused.code, "{kind} must equal kind (OBJ-2)")
	// Control: the path the body names takes it.
	putBot(t, name, "")
}

func objectsAdmission(t *testing.T) {
	name := unique("mira")
	unknown := api(t, http.MethodPut, "/objects/Bot/"+name, []byte(fmt.Sprintf(
		`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q},"spec":{"persona":{"role":"Game Lead"},"agent":{"harness":"claude-code"},"noSuchField":1}}`, name)))
	assert.Equal(t, http.StatusBadRequest, unknown.status, unknown.raw)
	assert.Equal(t, v1alpha1.ErrInvalidObject, unknown.code, "a field interface 1 does not name is refused (OBJ-3)")
	missing := api(t, http.MethodPut, "/objects/Bot/"+name, []byte(fmt.Sprintf(
		`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q},"spec":{"persona":{"role":"Game Lead"}}}`, name)))
	assert.Equal(t, v1alpha1.ErrInvalidObject, missing.code, "an object missing a required field is refused (OBJ-3): %s", missing.raw)
	elsewhere := api(t, http.MethodPut, "/objects/Bot/"+name, []byte(fmt.Sprintf(
		`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q,"namespace":"%s-not"},"spec":{"persona":{"role":"Game Lead"},"agent":{"harness":"claude-code"}}}`,
		name, place(t).Namespace)))
	assert.Equal(t, http.StatusConflict, elsewhere.status, elsewhere.raw)
	assert.Equal(t, v1alpha1.ErrNamespaceMismatch, elsewhere.code, "another namespace than the place's is refused (OBJ-3)")
	assert.Equal(t, http.StatusNotFound, api(t, http.MethodGet, "/objects/Bot/"+name, nil).status, "a refused object is not kept")

	// Control: the same object, admissible, in the place's namespace and with a status, is taken, and
	// its status ignored.
	withStatus := api(t, http.MethodPut, "/objects/Bot/"+name, []byte(fmt.Sprintf(
		`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q,"namespace":%q},"spec":{"persona":{"role":"Game Lead"},"agent":{"harness":"claude-code"}},"status":{"observedGeneration":99}}`,
		name, place(t).Namespace)))
	require.Equal(t, http.StatusCreated, withStatus.status, withStatus.raw)
	var entry v1alpha1.Entry
	withStatus.unmarshal(t, &entry)
	assert.NotEqual(t, int64(99), objectOf(t, entry).Status.ObservedGeneration, "a PUT's status is ignored (OBJ-3)")
}

func objectsRefusesUnknownBinding(t *testing.T) {
	name, owner := unique("mira"), unique("controller")
	refused := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, owner, "Game Lead"))
	assert.Equal(t, http.StatusConflict, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.ErrUnknownBinding, refused.code, "an owner no binding names is refused (OBJ-4)")
	// Control: once the binding is held, the same object is taken, and is its owner's.
	put := api(t, http.MethodPut, "/bindings/"+owner, binding(owner))
	require.Equal(t, http.StatusCreated, put.status, put.raw)
	assert.Equal(t, owner, putBot(t, name, owner).Owner, "the owner is the managed-by marker (OBJ-4)")
}

func objectsRefusesOwnerChange(t *testing.T) {
	owner := putBinding(t)
	name := unique("mira")
	putBot(t, name, owner)
	refused := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Game Lead"))
	assert.Equal(t, http.StatusConflict, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.ErrOwnerConflict, refused.code, "a PUT may not change the owner (OBJ-5)")
	deleted := api(t, http.MethodDelete, "/objects/Bot/"+name+"?owner="+v1alpha1.OwnerCluster, nil)
	assert.Equal(t, http.StatusConflict, deleted.status, deleted.raw)
	assert.Equal(t, v1alpha1.ErrOwnerConflict, deleted.code, "a DELETE naming another owner is refused (OBJ-5)")
	// Control: the owner's own PUT and DELETE are taken.
	assert.Equal(t, http.StatusOK, api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, owner, "Art Director")).status)
	assert.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/objects/Bot/"+name+"?owner="+owner, nil).status)
}

func objectsFileReadOnly(t *testing.T) {
	name := unique("mira")
	runFile(t, bot(name, "", "Game Lead"), "file-object")
	entry := getEntry(t, "Bot", name)
	assert.Equal(t, v1alpha1.OriginFile, entry.Origin, "an object of the declarations directory is of origin file (OBJ-1)")
	put := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"))
	assert.Equal(t, http.StatusForbidden, put.status, put.raw)
	assert.Equal(t, v1alpha1.ErrReadOnly, put.code, "a file's object is not written through the API (OBJ-6)")
	deleted := api(t, http.MethodDelete, "/objects/Bot/"+name, nil)
	assert.Equal(t, v1alpha1.ErrReadOnly, deleted.code, "a file's object is not deleted through the API (OBJ-6)")
	assert.NotContains(t, string(objectOf(t, getEntry(t, "Bot", name)).Spec), "Art Director")

	// A file's object takes the place of an API's of the same kind and name (OBJ-6).
	both := unique("mira")
	putBot(t, both, "")
	runFile(t, bot(both, "", "Art Director"), "file-object")
	assert.Equal(t, v1alpha1.OriginFile, getEntry(t, "Bot", both).Origin, "the file wins (OBJ-6)")

	// Control: an API object's PUT is taken.
	other := unique("mira")
	putBot(t, other, "")
	assert.Equal(t, http.StatusOK, api(t, http.MethodPut, "/objects/Bot/"+other, bot(other, "", "Art Director")).status)
}

func objectsPreconditions(t *testing.T) {
	name := unique("mira")
	created := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Game Lead"), "If-None-Match: *")
	require.Equal(t, http.StatusCreated, created.status, "If-None-Match: * creates where nothing exists (OBJ-7): %s", created.raw)
	var entry v1alpha1.Entry
	created.unmarshal(t, &entry)
	again := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"), "If-None-Match: *")
	assert.Equal(t, http.StatusPreconditionFailed, again.status, again.raw)
	assert.Equal(t, v1alpha1.ErrPreconditionFailed, again.code, "If-None-Match: * refuses an existing object (OBJ-7)")
	stale := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"), `If-Match: "`+entry.Revision+`-stale"`)
	assert.Equal(t, v1alpha1.ErrPreconditionFailed, stale.code, "If-Match refuses another revision (OBJ-7)")
	absent := unique("absent")
	missing := api(t, http.MethodPut, "/objects/Bot/"+absent, bot(absent, "", "Art Director"), `If-Match: "`+entry.Revision+`"`)
	assert.Equal(t, v1alpha1.ErrPreconditionFailed, missing.code, "If-Match refuses an object that does not exist (OBJ-7)")
	staleDelete := api(t, http.MethodDelete, "/objects/Bot/"+name, nil, `If-Match: "`+entry.Revision+`-stale"`)
	assert.Equal(t, v1alpha1.ErrPreconditionFailed, staleDelete.code, "If-Match holds for a DELETE (OBJ-7)")
	// Control: the current revision is taken.
	current := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"), `If-Match: "`+entry.Revision+`"`)
	assert.Equal(t, http.StatusOK, current.status, current.raw)
}

func objectsDelete(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	require.Equal(t, http.StatusOK, api(t, http.MethodPost, "/objects/Bot/"+name+"/stop", nil).status)
	assert.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/objects/Bot/"+name, nil).status, "OBJ-8")
	missing := api(t, http.MethodDelete, "/objects/Bot/"+name, nil)
	assert.Equal(t, http.StatusNotFound, missing.status)
	assert.Equal(t, v1alpha1.ErrNotFound, missing.code, "deleting what does not exist is 404 (OBJ-8)")
	assert.False(t, putBot(t, name, "").Stopped, "deleting a Bot clears its stop flag (OBJ-8)")
}

func stopStopsAndStarts(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	for range 2 {
		stopped := api(t, http.MethodPost, "/objects/Bot/"+name+"/stop", nil)
		require.Equal(t, http.StatusOK, stopped.status, "stop answers 200 each time (STOP-1): %s", stopped.raw)
		var entry v1alpha1.Entry
		stopped.unmarshal(t, &entry)
		assert.True(t, entry.Stopped, "STOP-1")
	}
	status, reason, message, ok := available(t, getEntry(t, "Bot", name))
	require.True(t, ok, "a stopped Bot carries its Available condition (STOP-3)")
	assert.Equal(t, "False", status, "STOP-3")
	assert.Equal(t, v1alpha1.ReasonStopped, reason, "STOP-3")
	assert.NotEmpty(t, message, "STOP-3")
	for range 2 {
		started := api(t, http.MethodPost, "/objects/Bot/"+name+"/start", nil)
		require.Equal(t, http.StatusOK, started.status, "start answers 200 each time (STOP-1): %s", started.raw)
		var entry v1alpha1.Entry
		started.unmarshal(t, &entry)
		assert.False(t, entry.Stopped, "STOP-1")
	}
	_, reason, _, _ = available(t, getEntry(t, "Bot", name))
	assert.NotEqual(t, v1alpha1.ReasonStopped, reason, "a started Bot is no longer Stopped (STOP-4)")
	missing := api(t, http.MethodPost, "/objects/Bot/"+unique("missing")+"/stop", nil)
	assert.Equal(t, http.StatusNotFound, missing.status, "STOP-1")
	assert.Equal(t, v1alpha1.ErrNotFound, missing.code)
	// The flag applies to a Bot of origin file (STOP-1).
	file := unique("mira")
	runFile(t, bot(file, "", "Game Lead"), "file-object")
	assert.Equal(t, http.StatusOK, api(t, http.MethodPost, "/objects/Bot/"+file+"/stop", nil).status, "STOP-1")
}

func stopFlagOutlivesPut(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	require.Equal(t, http.StatusOK, api(t, http.MethodPost, "/objects/Bot/"+name+"/stop", nil).status)
	replaced := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"))
	require.Equal(t, http.StatusOK, replaced.status, replaced.raw)
	var entry v1alpha1.Entry
	replaced.unmarshal(t, &entry)
	assert.True(t, entry.Stopped, "a PUT that replaces the Bot keeps its flag (STOP-2)")
	assert.True(t, getEntry(t, "Bot", name).Stopped, "STOP-2")
}

func workspacesRead(t *testing.T) {
	name, other := unique("ws"), unique("ws")
	for _, n := range []string{other, name} {
		runFile(t, v1alpha1.Workspace{Name: n, Provider: "local", Phase: "running", For: v1alpha1.Ref{Kind: v1alpha1.KindBot, Name: "mira"}, Holder: "mira"}, "workspace", "put")
	}
	got := api(t, http.MethodGet, "/workspaces/"+name, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var ws v1alpha1.Workspace
	got.unmarshal(t, &ws)
	assert.Equal(t, v1alpha1.Workspace{Name: name, Provider: "local", Phase: "running", For: v1alpha1.Ref{Kind: v1alpha1.KindBot, Name: "mira"}, Holder: "mira"}, ws, "WS-1")
	list := api(t, http.MethodGet, "/workspaces", nil)
	var items v1alpha1.List[v1alpha1.Workspace]
	list.unmarshal(t, &items)
	var listed []string
	for _, w := range items.Items {
		listed = append(listed, w.Name)
	}
	assert.IsIncreasing(t, listed, "a list is sorted by name (WS-1)")
	assert.Subset(t, listed, []string{name, other})
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		written := api(t, method, "/workspaces/"+name, []byte(got.raw))
		assert.GreaterOrEqual(t, written.status, 400, "a workspace is not written through the API (WS-2): %s %s", method, written.raw)
	}
	run(t, "workspace", "delete", name)
	assert.Equal(t, http.StatusNotFound, api(t, http.MethodGet, "/workspaces/"+name, nil).status, "a deleted workspace is not answered")
}

func bindingsPut(t *testing.T) {
	name := putBinding(t)
	got := api(t, http.MethodGet, "/bindings/"+name, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var b v1alpha1.Binding
	got.unmarshal(t, &b)
	assert.Equal(t, v1alpha1.OriginAPI, b.Origin, "BIND-1")
	assert.NotEmpty(t, b.Revision, "BIND-1")
	assert.Equal(t, "https://controller.example/token", b.BotTokenURL)
	replaced := api(t, http.MethodPut, "/bindings/"+name, binding(name), `If-Match: "`+b.Revision+`"`)
	assert.Equal(t, http.StatusOK, replaced.status, "a PUT of an existing binding replaces it (BIND-2): %s", replaced.raw)
	stale := api(t, http.MethodPut, "/bindings/"+name, binding(name), `If-Match: "`+b.Revision+`"`)
	assert.Equal(t, v1alpha1.ErrPreconditionFailed, stale.code, "If-Match holds for a binding (BIND-2)")
	mismatch := api(t, http.MethodPut, "/bindings/"+unique("other"), binding(name))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, mismatch.code, "{name} must equal the body's name (BIND-2)")
	cluster := api(t, http.MethodPut, "/bindings/"+v1alpha1.OwnerCluster, binding(v1alpha1.OwnerCluster))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, cluster.code, "a binding is never named cluster (BIND-1)")
	list := api(t, http.MethodGet, "/bindings", nil)
	assert.Contains(t, list.raw, `"`+name+`"`)
}

func bindingsFileReadOnly(t *testing.T) {
	name := unique("controller")
	var b v1alpha1.Binding
	require.NoError(t, json.Unmarshal(binding(name), &b))
	runFile(t, b, "file-binding")
	got := api(t, http.MethodGet, "/bindings/"+name, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	got.unmarshal(t, &b)
	assert.Equal(t, v1alpha1.OriginFile, b.Origin, "BIND-1")
	put := api(t, http.MethodPut, "/bindings/"+name, binding(name))
	assert.Equal(t, http.StatusForbidden, put.status, put.raw)
	assert.Equal(t, v1alpha1.ErrReadOnly, put.code, "BIND-3")
	assert.Equal(t, v1alpha1.ErrReadOnly, api(t, http.MethodDelete, "/bindings/"+name, nil).code, "BIND-3")
	// Control: an API binding is deleted.
	assert.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/bindings/"+putBinding(t), nil).status)
}

func bindingsRefusesDeleteInUse(t *testing.T) {
	owner := putBinding(t)
	name := unique("mira")
	putBot(t, name, owner)
	refused := api(t, http.MethodDelete, "/bindings/"+owner, nil)
	assert.Equal(t, http.StatusConflict, refused.status, refused.raw)
	assert.Equal(t, v1alpha1.ErrOwnerConflict, refused.code, "a binding an object names is not deleted (BIND-4)")
	// Control: once no object names it, it is deleted.
	require.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/objects/Bot/"+name+"?owner="+owner, nil).status)
	assert.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/bindings/"+owner, nil).status)
}

// newRegistration creates a registration of a token of its own, and answers it and the token.
func newRegistration(t *testing.T) (v1alpha1.Registration, string) {
	t.Helper()
	token := "conformance-token-" + unique("secret")
	body, err := json.Marshal(v1alpha1.NewRegistration{Controller: "conformance", Token: token})
	require.NoError(t, err)
	created := api(t, http.MethodPost, "/registrations", body)
	require.Equal(t, http.StatusCreated, created.status, created.raw)
	assert.NotContains(t, created.raw, token, "a create's answer leaves the token out (REG-1)")
	var reg v1alpha1.Registration
	created.unmarshal(t, &reg)
	return reg, token
}

func registrationsNoToken(t *testing.T) {
	cursor := stateOf(t).Cursor
	reg, token := newRegistration(t)
	assert.Regexp(t, uuid, reg.ID, "REG-1")
	assert.Equal(t, "conformance", reg.Controller, "REG-1")
	assert.Equal(t, v1alpha1.RegistrationPending, reg.State, "REG-1")
	for _, path := range []string{"/registrations", "/registrations/" + reg.ID, "/state", "/changes?wait=0&after=" + cursor} {
		got := api(t, http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, got.status, got.raw)
		assert.Contains(t, got.raw, reg.ID, path)
		assert.NotContains(t, got.raw, token, "no answer but a claim's carries the token (REG-2): %s", path)
	}
	long := api(t, http.MethodPost, "/registrations", []byte(`{"controller":"conformance","token":"`+strings.Repeat("t", 4097)+`"}`))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, long.code, "a token is at most 4096 bytes (REG-1)")
	label := api(t, http.MethodPost, "/registrations", []byte(`{"controller":"Not A Label","token":"t"}`))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, label.code, "a controller is a DNS label (REG-1)")
	// Control: a token of 4096 bytes is taken.
	assert.Equal(t, http.StatusCreated, api(t, http.MethodPost, "/registrations", []byte(`{"controller":"conformance","token":"`+strings.Repeat("t", 4096)+`"}`)).status)
}

func registrationsOneClaim(t *testing.T) {
	reg, token := newRegistration(t)
	const claims = 8
	answers := make([]answer, claims)
	var wg sync.WaitGroup
	for i := range claims {
		wg.Go(func() { answers[i] = api(t, http.MethodPost, "/registrations/"+reg.ID+"/claim", nil) })
	}
	wg.Wait()
	won := 0
	for _, a := range answers {
		switch a.status {
		case http.StatusOK:
			won++
			var claimed v1alpha1.Claimed
			a.unmarshal(t, &claimed)
			assert.Equal(t, token, claimed.Token, "the first claim answers the token (REG-4)")
		default:
			assert.Equal(t, http.StatusConflict, a.status, a.raw)
			assert.Equal(t, v1alpha1.ErrAlreadyClaimed, a.code, "REG-4")
		}
	}
	assert.Equal(t, 1, won, "of claims at once, one is answered 200 (REG-4)")
	later := api(t, http.MethodPost, "/registrations/"+reg.ID+"/claim", nil)
	assert.Equal(t, v1alpha1.ErrAlreadyClaimed, later.code, "every later claim is refused (REG-4)")
	got := api(t, http.MethodGet, "/registrations/"+reg.ID, nil)
	assert.Contains(t, got.raw, `"`+v1alpha1.RegistrationClaimed+`"`, "a claimed registration is Claimed (REG-4)")
	assert.NotContains(t, got.raw, token)
	missing := api(t, http.MethodPost, "/registrations/00000000-0000-4000-8000-000000000000/claim", nil)
	assert.Equal(t, http.StatusNotFound, missing.status)
}

func registrationsReport(t *testing.T) {
	reg, _ := newRegistration(t)
	early := api(t, http.MethodPost, "/registrations/"+reg.ID+"/report", []byte(`{"state":"Registered","message":"done"}`))
	assert.Equal(t, http.StatusConflict, early.status, early.raw)
	assert.Equal(t, v1alpha1.ErrAlreadyClaimed, early.code, "a report of a Pending registration is refused (REG-5)")
	require.Equal(t, http.StatusOK, api(t, http.MethodPost, "/registrations/"+reg.ID+"/claim", nil).status)
	bogus := api(t, http.MethodPost, "/registrations/"+reg.ID+"/report", []byte(`{"state":"Pending"}`))
	assert.Equal(t, v1alpha1.ErrInvalidRequest, bogus.code, "a report's state is Registered or Failed (REG-5)")
	// Control: a report of the Claimed registration is taken.
	reported := api(t, http.MethodPost, "/registrations/"+reg.ID+"/report", []byte(`{"state":"Registered","message":"done"}`))
	require.Equal(t, http.StatusOK, reported.status, reported.raw)
	reported.unmarshal(t, &reg)
	assert.Equal(t, v1alpha1.RegistrationRegistered, reg.State, "REG-5")
	assert.Equal(t, "done", reg.Message, "REG-5")
	again := api(t, http.MethodPost, "/registrations/"+reg.ID+"/report", []byte(`{"state":"Failed"}`))
	assert.Equal(t, v1alpha1.ErrAlreadyClaimed, again.code, "a report of a Registered registration is refused (REG-5)")
}

func jwks(t *testing.T) jose.JSONWebKeySet {
	t.Helper()
	got := api(t, http.MethodGet, "/credentials/jwks", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var set jose.JSONWebKeySet
	got.unmarshal(t, &set)
	return set
}

func runCredential(t *testing.T, args ...string) string {
	t.Helper()
	var answer struct {
		Credential string `json:"credential"`
	}
	require.NoError(t, json.Unmarshal(run(t, append([]string{"credential"}, args...)...), &answer))
	require.NotEmpty(t, answer.Credential)
	return answer.Credential
}

// verify checks a credential against set, and answers its claims.
func verify(credential string, set jose.JSONWebKeySet) (jwt.Claims, string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return jwt.Claims{}, "", err
	}
	kid := token.Headers[0].KeyID
	keys := set.Key(kid)
	if len(keys) == 0 {
		return jwt.Claims{}, kid, fmt.Errorf("the JWKS holds no key %q", kid)
	}
	var claims jwt.Claims
	return claims, kid, token.Claims(keys[0].Key, &claims)
}

func credentialsVerify(t *testing.T) {
	set := jwks(t)
	require.NotEmpty(t, set.Keys, "CRED-1")
	for _, key := range set.Keys {
		assert.NotEmpty(t, key.KeyID, "CRED-1")
		assert.Equal(t, string(jose.ES256), key.Algorithm, "CRED-1")
		assert.Equal(t, "sig", key.Use, "CRED-1")
		assert.True(t, key.IsPublic(), "the JWKS holds public keys alone (CRED-1)")
	}
	p := place(t)
	claims, _, err := verify(runCredential(t, "conformance-audience"), set)
	require.NoError(t, err, "a credential verifies against the JWKS (CRED-2)")
	assert.Equal(t, v1alpha1.IssuerPrefix+p.ID, claims.Issuer, "CRED-2")
	assert.Equal(t, p.Host.Instance, claims.Subject, "CRED-2")
	assert.Equal(t, jwt.Audience{"conformance-audience"}, claims.Audience, "CRED-2")
	require.NotNil(t, claims.IssuedAt)
	require.NotNil(t, claims.Expiry)
	assert.LessOrEqual(t, claims.Expiry.Time().Sub(claims.IssuedAt.Time()), time.Hour, "CRED-2")
	assert.NotEmpty(t, claims.ID, "CRED-2")
	second, _, err := verify(runCredential(t, "conformance-audience"), set)
	require.NoError(t, err)
	assert.NotEqual(t, claims.ID, second.ID, "each credential's jti is unique (CRED-2)")
}

func stateOf(t *testing.T) v1alpha1.State {
	t.Helper()
	got := api(t, http.MethodGet, "/state", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var s v1alpha1.State
	got.unmarshal(t, &s)
	return s
}

// changes asks for the changes after cursor, waiting wait seconds.
func changes(t *testing.T, cursor string, wait int) (v1alpha1.Changes, answer) {
	t.Helper()
	got := api(t, http.MethodGet, fmt.Sprintf("/changes?after=%s&wait=%d", cursor, wait), nil)
	var c v1alpha1.Changes
	if got.status == http.StatusOK {
		got.unmarshal(t, &c)
	}
	return c, got
}

// changeOf is the change of key in c, and false where c has none.
func changeOf(c v1alpha1.Changes, typ, key string) (v1alpha1.Change, int) {
	var found v1alpha1.Change
	count := 0
	for _, change := range c.Changes {
		if change.Type == typ && change.Key == key {
			found, count = change, count+1
		}
	}
	return found, count
}

func watchState(t *testing.T) {
	owner := putBinding(t)
	name := unique("mira")
	putBot(t, name, owner)
	reg, _ := newRegistration(t)
	s := stateOf(t)
	assert.NotEmpty(t, s.Cursor, "WATCH-1")
	assert.Equal(t, place(t).ID, s.Place.ID, "WATCH-1")
	assert.NotNil(t, s.Workspaces, "WATCH-1")
	var objects, bindings, registrations []string
	for _, entry := range s.Objects {
		objects = append(objects, objectOf(t, entry).Metadata.Name)
	}
	for _, b := range s.Bindings {
		bindings = append(bindings, b.Name)
	}
	for _, r := range s.Registrations {
		registrations = append(registrations, r.ID)
	}
	assert.Contains(t, objects, name, "WATCH-1")
	assert.Contains(t, bindings, owner, "WATCH-1")
	assert.Contains(t, registrations, reg.ID, "WATCH-1")
	c, got := changes(t, s.Cursor, 0)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Empty(t, c.Changes, "the snapshot holds every change up to its cursor (WATCH-1)")
}

func watchAnswersAtOnce(t *testing.T) {
	cursor := stateOf(t).Cursor
	owner := putBinding(t)
	name := unique("mira")
	putBot(t, name, owner)
	require.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/objects/Bot/"+name+"?owner="+owner, nil).status)
	asked := time.Now()
	c, got := changes(t, cursor, v1alpha1.MaxWait)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.Less(t, time.Since(asked), 5*time.Second, "a change after the cursor is answered at once (WATCH-4)")
	assert.NotEqual(t, cursor, c.Cursor, "WATCH-2")
	added, _ := changeOf(c, v1alpha1.ChangeBinding, owner)
	var b v1alpha1.Binding
	require.NoError(t, json.Unmarshal(added.Value, &b), "a change carries the resource's value (WATCH-2): %s", got.raw)
	assert.Equal(t, owner, b.Name, "WATCH-2")
	deleted, _ := changeOf(c, v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
	assert.True(t, deleted.Deleted, "a deletion is a change with deleted (WATCH-2): %s", got.raw)
	assert.Empty(t, deleted.Value, "WATCH-2")
}

func watchHolds(t *testing.T) {
	cursor := stateOf(t).Cursor
	asked := time.Now()
	c, got := changes(t, cursor, 1)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	assert.GreaterOrEqual(t, time.Since(asked), 900*time.Millisecond, "a request with no change is held for wait (WATCH-4)")
	assert.Equal(t, cursor, c.Cursor, "an answer with no change carries the same cursor (WATCH-4)")
	assert.NotNil(t, c.Changes, "WATCH-4")
	assert.Empty(t, c.Changes, "WATCH-4")

	name := unique("mira")
	putBot(t, name, "")
	cursor = stateOf(t).Cursor
	held := make(chan v1alpha1.Changes, 1)
	go func() {
		c, _ := changes(t, cursor, v1alpha1.MaxWait)
		held <- c
	}()
	time.Sleep(300 * time.Millisecond)
	changed := time.Now()
	require.Equal(t, http.StatusOK, api(t, http.MethodPost, "/objects/Bot/"+name+"/stop", nil).status)
	select {
	case c := <-held:
		assert.Less(t, time.Since(changed), 2*time.Second, "a held request is answered as soon as a change is made (WATCH-4, WATCH-6)")
		change, _ := changeOf(c, v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
		var entry v1alpha1.Entry
		require.NoError(t, json.Unmarshal(change.Value, &entry))
		assert.True(t, entry.Stopped, "the change carries the value at the time of the answer (WATCH-3)")
	case <-time.After(10 * time.Second):
		t.Fatal("a held request was not answered after a change (WATCH-4)")
	}
}

func watchCoalesces(t *testing.T) {
	cursor := stateOf(t).Cursor
	name := unique("mira")
	putBot(t, name, "")
	replaced := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"))
	require.Equal(t, http.StatusOK, replaced.status)
	var last v1alpha1.Entry
	replaced.unmarshal(t, &last)
	time.Sleep(time.Second)
	c, got := changes(t, cursor, 0)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	change, count := changeOf(c, v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
	assert.Equal(t, 1, count, "an answer names each key once (WATCH-3): %s", got.raw)
	var entry v1alpha1.Entry
	require.NoError(t, json.Unmarshal(change.Value, &entry))
	assert.Equal(t, last.Revision, entry.Revision, "with its value at the time of the answer (WATCH-3)")
}

func watchRefusesWait(t *testing.T) {
	cursor := stateOf(t).Cursor
	for _, wait := range []int{-1, v1alpha1.MaxWait + 1} {
		_, got := changes(t, cursor, wait)
		assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
		assert.Equal(t, v1alpha1.ErrInvalidRequest, got.code, "wait is from 0 to 50 (WATCH-4)")
	}
	// Control: a wait in range is taken.
	_, got := changes(t, cursor, 0)
	assert.Equal(t, http.StatusOK, got.status, got.raw)
}

func watchHolds16(t *testing.T) {
	cursor := stateOf(t).Cursor
	const held = 16
	statuses := make([]int, held)
	var wg sync.WaitGroup
	for i := range held {
		wg.Go(func() {
			_, got := changes(t, cursor, 2)
			statuses[i] = got.status
		})
	}
	wg.Wait()
	for _, status := range statuses {
		assert.Equal(t, http.StatusOK, status, "16 changes requests are held at once (WATCH-7)")
	}
}

func restartExpires(t *testing.T) {
	before := stateOf(t)
	reg, _ := newRegistration(t)
	name := unique("mira")
	putBot(t, name, "")
	require.Equal(t, http.StatusOK, api(t, http.MethodPost, "/objects/Bot/"+name+"/stop", nil).status)
	owner := putBinding(t)
	credential := runCredential(t, "conformance-audience")
	_, kid, err := verify(credential, jwks(t))
	require.NoError(t, err)

	run(t, "restart")

	_, expired := changes(t, before.Cursor, 0)
	assert.Equal(t, http.StatusGone, expired.status, expired.raw)
	assert.Equal(t, v1alpha1.ErrCursorExpired, expired.code, "a cursor of another start is refused (WATCH-5)")
	assert.Equal(t, http.StatusNotFound, api(t, http.MethodGet, "/registrations/"+reg.ID, nil).status, "a restart drops every registration (REG-6)")
	set := jwks(t)
	assert.Empty(t, set.Key(kid), "the keys of an earlier start are gone (CRED-3)")
	_, _, err = verify(credential, set)
	assert.Error(t, err, "a credential of an earlier start no longer verifies (CRED-3)")
	assert.Equal(t, before.Place.ID, place(t).ID, "the place's id outlives a restart (PLACE-1)")
	assert.True(t, getEntry(t, "Bot", name).Stopped, "the stop flag outlives a restart (DMN-4)")
	assert.Equal(t, http.StatusOK, api(t, http.MethodGet, "/bindings/"+owner, nil).status, "a binding outlives a restart (DMN-4)")
	// Control: a cursor of this start is taken, and a credential of it verifies.
	_, got := changes(t, stateOf(t).Cursor, 0)
	assert.Equal(t, http.StatusOK, got.status, got.raw)
	_, _, err = verify(runCredential(t, "conformance-audience"), set)
	assert.NoError(t, err)
}

// since020 skips a test of release 0.2.0 against a daemon that serves an earlier one.
func since020(test func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) {
		var versions v1alpha1.Versions
		do(t, socket, http.MethodGet, v1alpha1.VersionsPath, nil).unmarshal(t, &versions)
		for _, v := range versions.Versions {
			if v.Version == v1alpha1.Version && strings.HasPrefix(v.SpecRelease, "0.1.") {
				t.Skipf("the daemon serves %s %s, before 0.2.0", v.Version, v.SpecRelease)
			}
		}
		test(t)
	}
}

// busyBot is a new Bot with a current task.
func busyBot(t *testing.T) string {
	t.Helper()
	name := unique("mira")
	putBot(t, name, "")
	run(t, "task", "start", name, "a-task")
	return name
}

func stop(t *testing.T, name, query string) v1alpha1.Entry {
	t.Helper()
	got := api(t, http.MethodPost, "/objects/Bot/"+name+"/stop"+query, nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var entry v1alpha1.Entry
	got.unmarshal(t, &entry)
	return entry
}

func activityOf(t *testing.T, name string) v1alpha1.Activity {
	t.Helper()
	got := api(t, http.MethodGet, "/objects/Bot/"+name+"/activity", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	var activity v1alpha1.Activity
	got.unmarshal(t, &activity)
	return activity
}

func stopNowEndsTask(t *testing.T) {
	for _, query := range []string{"", "?mode=now"} {
		name := busyBot(t)
		stop(t, name, "?mode=after-current")
		entry := stop(t, name, query)
		assert.True(t, entry.Stopped, "now stops at once, a pending stop included (STOP-5)")
		assert.False(t, entry.Stopping, "STOP-5")
		activity := activityOf(t, name)
		assert.Nil(t, activity.Current, "ACT-4")
		require.Len(t, activity.Finished, 1)
		assert.Equal(t, v1alpha1.OutcomeCancelled, activity.Finished[0].Outcome, "a task a stop cut short (ACT-4)")
	}
}

func stopAfterCurrentWaits(t *testing.T) {
	name := busyBot(t)
	before := getEntry(t, "Bot", name)
	for range 2 {
		entry := stop(t, name, "?mode=after-current")
		assert.True(t, entry.Stopping, "STOP-6, STOP-9")
		assert.False(t, entry.Stopped, "STOP-6")
		assert.NotNil(t, entry.Activity.Current, "the current task runs on (STOP-6)")
		assert.NotEqual(t, before.Revision, entry.Revision, "stopping changes the revision (ACT-7)")
	}
	_, reason, _, _ := available(t, getEntry(t, "Bot", name))
	assert.NotEqual(t, v1alpha1.ReasonStopped, reason, "Available is left as it was (STOP-6)")
	replaced := api(t, http.MethodPut, "/objects/Bot/"+name, bot(name, "", "Art Director"))
	require.Equal(t, http.StatusOK, replaced.status, replaced.raw)
	assert.True(t, getEntry(t, "Bot", name).Stopping, "a PUT keeps a pending stop (STOP-9)")
	run(t, "task", "end", name, v1alpha1.OutcomeDone)
	entry := getEntry(t, "Bot", name)
	assert.True(t, entry.Stopped, "STOP-7")
	assert.False(t, entry.Stopping, "STOP-7")
	_, reason, _, _ = available(t, entry)
	assert.Equal(t, v1alpha1.ReasonStopped, reason, "STOP-7, STOP-3")
}

func stopAfterCurrentCancelled(t *testing.T) {
	name := busyBot(t)
	stop(t, name, "?mode=after-current")
	got := api(t, http.MethodPost, "/objects/Bot/"+name+"/start", nil)
	require.Equal(t, http.StatusOK, got.status, got.raw)
	run(t, "task", "end", name, v1alpha1.OutcomeDone)
	entry := getEntry(t, "Bot", name)
	assert.False(t, entry.Stopping, "STOP-8")
	assert.False(t, entry.Stopped, "a cancelled stop does not complete (STOP-8)")
}

func stopAfterCurrentIdle(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	entry := stop(t, name, "?mode=after-current")
	assert.True(t, entry.Stopped, "STOP-7")
	assert.False(t, entry.Stopping, "STOP-7")
	again := stop(t, name, "?mode=after-current")
	assert.Equal(t, entry.Revision, again.Revision, "a stopped Bot is left as it is (STOP-9)")
}

func stopRefusesMode(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	got := api(t, http.MethodPost, "/objects/Bot/"+name+"/stop?mode=later", nil)
	assert.Equal(t, http.StatusBadRequest, got.status, got.raw)
	assert.Equal(t, v1alpha1.ErrInvalidRequest, got.code, "STOP-5")
	assert.False(t, getEntry(t, "Bot", name).Stopped, "STOP-5")
	// Control: a known mode is taken.
	stop(t, name, "?mode=now")
}

func activityRecords(t *testing.T) {
	name := unique("mira")
	created := putBot(t, name, "")
	require.NotNil(t, created.Activity, "ACT-2")
	assert.Empty(t, created.Activity.Finished)
	cursor := stateOf(t).Cursor
	run(t, "task", "start", name, "first")
	c, _ := changes(t, cursor, 0)
	change, count := changeOf(c, v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
	require.Equal(t, 1, count, "a task is a change of the object (ACT-7)")
	var entry v1alpha1.Entry
	require.NoError(t, json.Unmarshal(change.Value, &entry))
	require.NotNil(t, entry.Activity.Current, "ACT-2")
	assert.Equal(t, "first", entry.Activity.Current.Summary)
	assert.False(t, entry.Activity.Current.StartedAt.IsZero())
	assert.Equal(t, created.Revision, entry.Revision, "activity leaves the revision (ACT-7)")

	run(t, "task", "start", name, "second")
	run(t, "task", "end", name, v1alpha1.OutcomeFailed, "--link", "https://example.com/1")
	activity := activityOf(t, name)
	assert.Nil(t, activity.Current)
	require.Len(t, activity.Finished, 2)
	assert.Equal(t, "second", activity.Finished[0].Summary, "newest first (ACT-2)")
	assert.Equal(t, v1alpha1.OutcomeFailed, activity.Finished[0].Outcome)
	assert.Equal(t, []v1alpha1.Link{{URL: "https://example.com/1"}}, activity.Finished[0].Links, "ACT-4")
	assert.Equal(t, v1alpha1.OutcomeCancelled, activity.Finished[1].Outcome, "a replaced task (ACT-8)")

	missing := api(t, http.MethodGet, "/objects/Bot/"+unique("missing")+"/activity", nil)
	assert.Equal(t, v1alpha1.ErrNotFound, missing.code, "ACT-2")
	require.Equal(t, http.StatusNoContent, api(t, http.MethodDelete, "/objects/Bot/"+name, nil).status)
	assert.Empty(t, putBot(t, name, "").Activity.Finished, "DELETE drops activity (ACT-6)")
}

func activityExpires(t *testing.T) {
	name := busyBot(t)
	run(t, "task", "end", name, v1alpha1.OutcomeDone, "--ago", "25h")
	run(t, "task", "start", name, "recent")
	run(t, "task", "end", name, v1alpha1.OutcomeDone, "--ago", "23h")
	activity := activityOf(t, name)
	require.Len(t, activity.Finished, 1, "ACT-5")
	assert.Equal(t, "recent", activity.Finished[0].Summary)
}

func activityBounded(t *testing.T) {
	name := unique("mira")
	putBot(t, name, "")
	for i := range v1alpha1.MaxFinished + 2 {
		run(t, "task", "start", name, fmt.Sprintf("task-%d", i))
	}
	run(t, "task", "end", name, v1alpha1.OutcomeDone)
	activity := activityOf(t, name)
	require.Len(t, activity.Finished, v1alpha1.MaxFinished, "ACT-5")
	assert.Equal(t, fmt.Sprintf("task-%d", v1alpha1.MaxFinished+1), activity.Finished[0].Summary, "the oldest go first (ACT-5)")
}

func activityRestart(t *testing.T) {
	name := busyBot(t)
	stop(t, name, "?mode=after-current")
	run(t, "restart")
	entry := getEntry(t, "Bot", name)
	assert.True(t, entry.Stopped, "STOP-10")
	assert.False(t, entry.Stopping, "STOP-10")
	assert.Nil(t, entry.Activity.Current, "ACT-6")
	assert.Empty(t, entry.Activity.Finished, "ACT-6")
}
