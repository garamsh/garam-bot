package daemon_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// clock is a clock a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logs is a log a place writes to and a test reads, from any goroutine.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// fixture is a place's options, its clock and its log, under one test's directory.
type fixture struct {
	opts  daemon.Options
	clock *clock
	logs  *logs
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{clock: newClock(), logs: &logs{}}
	f.opts = daemon.Options{
		StateDir:        filepath.Join(dir, "state"),
		DeclarationsDir: filepath.Join(dir, "declarations"),
		BindingsDir:     filepath.Join(dir, "bindings"),
		Logger:          slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:             f.clock.Now,
		EgressResolver:  resolveTestHost,
	}
	require.NoError(t, os.MkdirAll(f.opts.DeclarationsDir, 0o700))
	require.NoError(t, os.MkdirAll(f.opts.BindingsDir, 0o700))
	return f
}

// resolveTestHost resolves the egress hosts the tests declare, so no test reaches DNS.
func resolveTestHost(host string) ([]netip.Addr, error) {
	switch host {
	case "example.com":
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	case "private.example":
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}

	return nil, fmt.Errorf("the test has no address for %s", host)
}

// start starts the place, as a start of the daemon does.
func (f *fixture) start(t *testing.T) daemon.Service {
	t.Helper()
	svc, err := daemon.NewService(f.opts)
	require.NoError(t, err)
	return svc
}

// declare writes one declaration file.
func (f *fixture) declare(t *testing.T, file string, data []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.opts.DeclarationsDir, file), data, 0o600))
}

// kept is the state file as the place last wrote it.
func (f *fixture) kept(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.opts.StateDir, "state.json"))
	require.NoError(t, err)
	return string(data)
}

// bot is a Bot in interface 1's file form, owned by owner where owner is not empty.
func bot(name, owner, role string) []byte {
	labels := ""
	if owner != "" {
		labels = fmt.Sprintf(`,"labels":{%q:%q}`, "bot.garam.sh/managed-by", owner)
	}
	return []byte(fmt.Sprintf(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q%s},`+
		`"spec":{"persona":{"role":%q},"agent":{"harness":"claude-code"}}}`, name, labels, role))
}

func binding(name string) v1alpha1.Binding {
	return v1alpha1.Binding{Name: name, BotTokenURL: "https://controller.example/token", Trust: "-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"}
}

// stored is an entry's object as far as these tests read it.
type stored struct {
	Metadata struct {
		Generation int64 `json:"generation"`
	} `json:"metadata"`
	Spec struct {
		Persona struct {
			Role string `json:"role"`
		} `json:"persona"`
	} `json:"spec"`
	Status struct {
		ObservedGeneration int64 `json:"observedGeneration"`
		Conditions         []struct {
			Type               string `json:"type"`
			Status             string `json:"status"`
			Reason             string `json:"reason"`
			Message            string `json:"message"`
			ObservedGeneration int64  `json:"observedGeneration"`
		} `json:"conditions"`
	} `json:"status"`
}

func objectOf(t *testing.T, e v1alpha1.Entry) stored {
	t.Helper()
	var s stored
	require.NoError(t, json.Unmarshal(e.Object, &s))
	return s
}

func getBot(t *testing.T, svc daemon.Service, name string) v1alpha1.Entry {
	t.Helper()
	e, err := svc.Object(v1alpha1.KindBot, name)
	require.NoError(t, err)
	return e
}

func putBot(t *testing.T, svc daemon.Service, name, owner, role string) v1alpha1.Entry {
	t.Helper()
	e, _, err := svc.PutObject(v1alpha1.KindBot, name, bot(name, owner, role), daemon.Precondition{})
	require.NoError(t, err)
	return e
}

func TestNewServiceRefusesAPlaceItCannotName(t *testing.T) {
	for name, mutate := range map[string]func(*daemon.Options){
		"a namespace not a DNS label": func(o *daemon.Options) { o.Namespace = "Not_A_Label" },
		"a kind of no place":          func(o *daemon.Options) { o.Kind = "cloud" },
		"no state directory":          func(o *daemon.Options) { o.StateDir = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			mutate(&f.opts)
			_, err := daemon.NewService(f.opts)
			assert.Error(t, err)
		})
	}
	// Control: the same options unchanged start the place, of the defaults where unset.
	svc := newFixture(t).start(t)
	assert.Equal(t, "default", svc.Place().Namespace)
	assert.Equal(t, v1alpha1.PlacePC, svc.Place().Kind)
}
