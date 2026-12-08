package client

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// reply is one scripted answer of the suite's daemon.
type reply struct {
	status     int
	body       string
	retryAfter int
	// hangUp closes the connection without an answer.
	hangUp bool
}

// request is one request the suite's daemon was sent.
type request struct {
	method, path string
	query        map[string][]string
	body         string
}

// daemon is the suite's scripted daemon, on a socket the environment names (T-2). Each route answers
// its script's replies in order, then its default: discovery of v1alpha1, the state, and a changes
// request held until the client gives it up.
type daemon struct {
	t      *testing.T
	socket string

	mu       sync.Mutex
	requests []request
	scripts  map[string][]reply
	defaults map[string]reply
}

// The suite's own release, its place's answer and the paths it serves.
const (
	served     = `{"versions":[{"version":"v1alpha1","specRelease":"0.1.0"}],"daemon":{"version":"suite"},"declaration":{"versions":[{"version":"v1alpha1","specRelease":"0.2.0"}]}}`
	placeJSON  = `{"id":"7f1d0c56-2f5e-4c43-9b3e-5d8f8a6d2a11","kind":"pc","namespace":"default","providers":[],"host":{"state":"running","instance":"0a6c3b2e-6a15-4d8e-8f7e-2b9c1d4e5f60","since":"2026-11-29T00:00:00Z"}}`
	versions   = "GET " + v1alpha1.VersionsPath
	statePath  = "GET " + v1alpha1.Prefix + "/state"
	changesGet = "GET " + v1alpha1.Prefix + "/changes"
)

// entryJSON is an entry of the Bot name, reaching its model with the place's login.
func entryJSON(name string) string {
	return entryAuthKindJSON(name, v1alpha1.AuthKindSubscription)
}

// entryAuthKindJSON is an entry of the Bot name with the auth kind kind (OBJ-9).
func entryAuthKindJSON(name, kind string) string {
	return `{"object":{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"` + name +
		`","namespace":"default","generation":1},"spec":{"persona":{"role":"Game Lead"},"agent":{"harness":"claude-code"}}},"origin":"api","owner":"cluster","revision":"1","authKind":"` + kind + `"}`
}

// stateJSON is a state of the place holding one Bot, at cursor.
func stateJSON(cursor, bot string) string {
	return `{"place":` + placeJSON + `,"objects":[` + entryJSON(bot) + `],"workspaces":[],"bindings":[],"registrations":[],"cursor":"` + cursor + `"}`
}

func newDaemon(t *testing.T) *daemon {
	t.Helper()
	// A socket's path is short: t.TempDir's would hold the test's long name.
	dir, err := os.MkdirTemp("", "daemon-client-")
	if err != nil {
		t.Fatal(err)
	}
	d := &daemon{t: t, socket: filepath.Join(dir, "api.sock"), scripts: map[string][]reply{}, defaults: map[string]reply{
		versions:  {status: http.StatusOK, body: served},
		statePath: {status: http.StatusOK, body: stateJSON("boot.1", "mira")},
	}}
	listener, err := v1alpha1.Listen(d.socket, -1)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(d.serve)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.RemoveAll(dir)
	})
	t.Setenv(v1alpha1.SocketEnv, d.socket)
	return d
}

// then scripts route's next replies, route being "<method> <path>".
func (d *daemon) then(route string, replies ...reply) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scripts[route] = append(d.scripts[route], replies...)
}

// otherwise sets route's default reply.
func (d *daemon) otherwise(route string, r reply) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.defaults[route] = r
}

func (d *daemon) serve(w http.ResponseWriter, r *http.Request) {
	route := r.Method + " " + r.URL.Path
	body, _ := io.ReadAll(io.LimitReader(r.Body, v1alpha1.MaxBody))
	d.mu.Lock()
	d.requests = append(d.requests, request{method: r.Method, path: r.URL.Path, query: r.URL.Query(), body: string(body)})
	answer, scripted := reply{}, false
	if script := d.scripts[route]; len(script) > 0 {
		answer, d.scripts[route], scripted = script[0], script[1:], true
	}
	if !scripted {
		answer, scripted = d.defaults[route]
	}
	d.mu.Unlock()
	switch {
	case !scripted && route == changesGet:
		<-r.Context().Done()
	case !scripted:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found","message":"the suite's daemon has no such route"}`))
	case answer.hangUp:
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	default:
		w.Header().Set("Content-Type", "application/json")
		if answer.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(answer.retryAfter))
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	}
}

// sent answers the requests of route the daemon was sent, in order, route being "<method> <path>", or
// every request where route is empty.
func (d *daemon) sent(route string) []request {
	d.mu.Lock()
	defer d.mu.Unlock()
	var matched []request
	for _, r := range d.requests {
		if route == "" || r.method+" "+r.path == route {
			matched = append(matched, r)
		}
	}
	return matched
}

// failure is a reply of status with an error body.
func failure(status int, code string) reply {
	return reply{status: status, body: `{"error":"` + code + `","message":"scripted"}`}
}
