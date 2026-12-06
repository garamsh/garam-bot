package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/api/daemon/v1alpha1/reference"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// daemonFixtureVerb makes this test binary the fixture conformance.md's server suite of interface 12
// runs the daemon through: "daemon-fixture --dir DIR serve" serves the daemon's place on DIR's sockets,
// and every other subcommand is the reference's, which reaches the serving process at its control
// socket. The suite thereby runs against the daemon's own service, translator and directories.
const daemonFixtureVerb = "daemon-fixture"

// daemonFixtureIfRequested runs the fixture and exits where the binary was run as it.
func daemonFixtureIfRequested() {
	if len(os.Args) < 2 || os.Args[1] != daemonFixtureVerb {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := daemonFixture(ctx, os.Args[2:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func daemonFixture(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet(daemonFixtureVerb, flag.ContinueOnError)
	global.SetOutput(io.Discard)
	dir := global.String("dir", "", "")
	if err := global.Parse(args); err != nil || *dir == "" || global.Arg(0) != "serve" {
		return reference.Main(ctx, args, stdout, stderr)
	}
	if err := serveFixture(ctx, *dir, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// fixturePlace is the daemon's place as the fixture serves it, started again by restart.
type fixturePlace struct {
	dir    string
	logger *slog.Logger

	mu      sync.Mutex
	svc     daemon.Service
	api     http.Handler
	denied  http.Handler
	stopRun context.CancelFunc
	// tasks is the identifier of the task each Bot's host last began.
	tasks map[string]string
	// offset moves the place's clock, so a task is recorded as ended in the past.
	offset atomic.Int64
}

func (f *fixturePlace) now() time.Time { return time.Now().Add(time.Duration(f.offset.Load())) }

// start starts the place from what dir keeps, its host child running as a new instance each start.
func (f *fixturePlace) start(ctx context.Context) error {
	svc, err := daemon.NewService(daemon.Options{
		Namespace:       "default",
		Kind:            v1alpha1.PlacePC,
		StateDir:        filepath.Join(f.dir, "state"),
		DeclarationsDir: filepath.Join(f.dir, "declarations"),
		BindingsDir:     filepath.Join(f.dir, "bindings"),
		Logger:          f.logger,
		Now:             f.now,
	})
	if err != nil {
		return err
	}
	svc.SetHost(v1alpha1.HostRunning, newFixtureInstance(), "")
	runCtx, stopRun := context.WithCancel(ctx)
	go svc.Run(runCtx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopRun != nil {
		f.stopRun()
	}
	f.svc, f.stopRun, f.tasks = svc, stopRun, map[string]string{}
	f.api = daemon.NewHandler(svc, func() []int { return []int{os.Geteuid()} }, f.logger)
	f.denied = daemon.NewHandler(svc, func() []int { return nil }, f.logger)
	return nil
}

func (f *fixturePlace) current() (daemon.Service, http.Handler, http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.svc, f.api, f.denied
}

func serveFixture(ctx context.Context, dir string, stdout, stderr io.Writer) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for _, sub := range []string{"declarations", "bindings"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f := &fixturePlace{dir: dir, logger: slog.New(slog.NewJSONHandler(stderr, nil))}
	if err := f.start(ctx); err != nil {
		return err
	}
	handlers := []http.Handler{
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, api, _ := f.current(); api.ServeHTTP(w, r) }),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _, denied := f.current(); denied.ServeHTTP(w, r) }),
		f.control(ctx),
	}
	var listeners []net.Listener
	for _, file := range []string{reference.SocketFile, reference.DeniedSocketFile, reference.ControlFile} {
		l, err := v1alpha1.Listen(filepath.Join(dir, file), -1)
		if err != nil {
			return err
		}
		listeners = append(listeners, l)
	}
	failed := make(chan error, len(listeners))
	for i, l := range listeners {
		go func() { failed <- daemon.Serve(ctx, l, handlers[i]) }()
	}
	if err := json.NewEncoder(stdout).Encode(reference.Socket{Socket: filepath.Join(dir, reference.SocketFile)}); err != nil {
		return fmt.Errorf("print the ready line: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// control serves the reference's control protocol to the serving account alone. A file object or
// binding is written to the daemon's directory and read by a scan, as DMN-5 and BIND-3 read one.
func (f *fixturePlace) control(ctx context.Context) http.Handler {
	mux := http.NewServeMux()
	done := func(w http.ResponseWriter, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reference.Done{Done: true})
	}
	mux.HandleFunc("POST /file-object", func(w http.ResponseWriter, r *http.Request) {
		done(w, f.fileObject(r.Body))
	})
	mux.HandleFunc("POST /file-binding", func(w http.ResponseWriter, r *http.Request) {
		done(w, f.fileBinding(r.Body))
	})
	mux.HandleFunc("PUT /workspace", func(w http.ResponseWriter, r *http.Request) {
		var ws v1alpha1.Workspace
		err := json.NewDecoder(r.Body).Decode(&ws)
		if err == nil {
			svc, _, _ := f.current()
			err = svc.PutWorkspace(ws)
		}
		done(w, err)
	})
	mux.HandleFunc("DELETE /workspace/{name}", func(w http.ResponseWriter, r *http.Request) {
		svc, _, _ := f.current()
		svc.RemoveWorkspace(r.PathValue("name"))
		done(w, nil)
	})
	mux.HandleFunc("POST /task/start", func(w http.ResponseWriter, r *http.Request) {
		done(w, f.startTask(r.URL.Query().Get("bot"), r.URL.Query().Get("summary")))
	})
	mux.HandleFunc("POST /task/end", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var links []v1alpha1.Link
		for _, link := range q["link"] {
			links = append(links, v1alpha1.Link{URL: link})
		}
		ago, err := time.ParseDuration(q.Get("ago"))
		if err == nil {
			err = f.endTask(q.Get("bot"), q.Get("outcome"), links, ago)
		}
		done(w, err)
	})
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, _ *http.Request) {
		done(w, f.start(ctx))
	})
	mux.HandleFunc("POST /credential", func(w http.ResponseWriter, r *http.Request) {
		life, err := time.ParseDuration(r.URL.Query().Get("lifetime"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		svc, _, _ := f.current()
		credential, err := svc.Credential(r.URL.Query().Get("audience"), life)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reference.CredentialAnswer{Credential: credential})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), []int{os.Geteuid()}) {
			http.Error(w, "the peer's uid is not admitted", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// fileObject writes one declaration file, named by its object, and has the place read it.
func (f *fixturePlace) fileObject(body io.Reader) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	o, err := manifest.Parse(data)
	if err != nil {
		return err
	}
	kind, name := o.GetObjectKind().GroupVersionKind().Kind, o.GetName()
	if err := os.WriteFile(filepath.Join(f.dir, "declarations", kind+"-"+name+".json"), data, 0o600); err != nil {
		return err
	}
	svc, _, _ := f.current()
	svc.Rescan()
	entry, err := svc.Object(kind, name)
	if err != nil || entry.Origin != v1alpha1.OriginFile {
		return errors.New("the place did not admit the declaration file; its log names why")
	}
	return nil
}

// fileBinding writes one binding file, named by its binding, and has the place read it.
func (f *fixturePlace) fileBinding(body io.Reader) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	var b v1alpha1.Binding
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(f.dir, "bindings", filepath.Base(b.Name)+".json"), data, 0o600); err != nil {
		return err
	}
	svc, _, _ := f.current()
	svc.Rescan()
	got, err := svc.Binding(b.Name)
	if err != nil || got.Origin != v1alpha1.OriginFile {
		return errors.New("the place did not admit the binding file; its log names why")
	}
	return nil
}

// startTask is the host child beginning a task of a Bot. A stopped or stopping Bot takes no message.
func (f *fixturePlace) startTask(bot, summary string) error {
	svc, _, _ := f.current()
	entry, err := svc.Object(v1alpha1.KindBot, bot)
	if err != nil {
		return err
	}
	if entry.Stopped || entry.Stopping {
		return errors.New("a stopped or stopping Bot takes no new message")
	}
	id := "t-" + newFixtureInstance()
	f.mu.Lock()
	f.tasks[bot] = id
	f.mu.Unlock()
	return f.report(bot, id, hosting.Task{Summary: summary})
}

// endTask is the host child ending a Bot's task in hand, ago before now.
func (f *fixturePlace) endTask(bot, outcome string, links []v1alpha1.Link, ago time.Duration) error {
	svc, _, _ := f.current()
	activity, err := svc.Activity(bot)
	if err != nil {
		return err
	}
	if activity.Current == nil {
		return errors.New("no current task")
	}
	f.mu.Lock()
	id := f.tasks[bot]
	f.mu.Unlock()
	f.offset.Store(int64(-ago))
	defer f.offset.Store(0)
	return f.report(bot, id, hosting.Task{Summary: activity.Current.Summary, Outcome: outcome, Links: links})
}

// report takes a task report as interface 9's server does: checked, then handed to the place.
func (f *fixturePlace) report(bot, id string, task hosting.Task) error {
	if err := hosting.CheckTask(id, task); err != nil {
		return err
	}
	svc, _, _ := f.current()
	return svc.ReportTask(svc.Place().Host.Instance, bot, id, task)
}

// newFixtureInstance names one start's host child, a random version 4 UUID (PLACE-1).
func newFixtureInstance() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
