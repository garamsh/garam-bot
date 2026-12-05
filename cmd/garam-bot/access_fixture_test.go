package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace-access/v1alpha1/reference"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// accessFixtureVerb makes this test binary the fixture conformance.md's server suite of interface 7
// runs the daemon through, as hostingFixtureVerb does for interface 9: "access-fixture --dir DIR
// serve" serves the daemon's workspace server over the daemon's own service and workspacefake, and
// every other subcommand is the reference's. A daemon's one workload is its host child, so the
// fixture models the workloads the suite makes, a Bot's own among them, over places of one daemon's
// service each.
const accessFixtureVerb = "access-fixture"

const (
	// accessIssuer is what the reference's credential subcommand signs as.
	accessIssuer = "workspace-access-reference"
	fixtureClass = "standard"
	fixtureImage = "workspace.fixture.invalid/reference@sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"
)

// accessFixtureIfRequested runs the fixture and exits where the binary was run as it.
func accessFixtureIfRequested() {
	if len(os.Args) < 2 || os.Args[1] != accessFixtureVerb {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := accessFixture(ctx, os.Args[2:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func accessFixture(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet(accessFixtureVerb, flag.ContinueOnError)
	global.SetOutput(io.Discard)
	dir := global.String("dir", "", "")
	if err := global.Parse(args); err == nil && *dir != "" && global.Arg(0) == "serve" {
		if err := serveAccessFixture(ctx, *dir, stdout, stderr); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	// The reference's credentials name its own audience where none is asked for.
	if slices.Contains(args, "credential") && !slices.Contains(args, "--audience") {
		args = append(args, "--audience", daemon.WorkspaceAudience)
	}
	return reference.Main(ctx, args, stdout, stderr)
}

// accessInstance is one workload instance: a Bot's own, a host's, or with neither one that runs none.
type accessInstance struct {
	namespace string
	// bot is the single Bot's name, and empty for a host and for a workload of none.
	bot string
	// assigned are the identities the instance runs, by name.
	assigned  map[string]string
	host      bool
	container int
	ended     bool
}

type accessFixturePlaces struct {
	ctx      context.Context
	dir      string
	keys     jose.JSONWebKeySet
	logger   *slog.Logger
	provider *movedProvider
	offset   atomic.Int64
	maxDials atomic.Int64

	mu        sync.Mutex
	places    map[string]daemon.Service
	instances map[string]*accessInstance
}

func (p *accessFixturePlaces) now() time.Time { return time.Now().Add(time.Duration(p.offset.Load())) }

func (p *accessFixturePlaces) Trust() (string, jose.JSONWebKeySet) { return accessIssuer, p.keys }

func (p *accessFixturePlaces) Resolve(subject string) (daemon.AccessSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	inst, ok := p.instances[subject]
	if !ok || inst.ended {
		return daemon.AccessSession{}, daemon.ErrNoHost
	}
	session := daemon.AccessSession{Pin: subject + "/" + strconv.Itoa(inst.container), Single: inst.bot}
	session.Place = p.places[inst.namespace]
	assigned := make(map[string]string, len(inst.assigned))
	for name, uid := range inst.assigned {
		assigned[name] = uid
	}
	session.Assigned = func(name string) (string, bool) {
		uid, ok := assigned[name]
		return uid, ok
	}
	return session, nil
}

func serveAccessFixture(ctx context.Context, dir string, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	listener, origin, trust, err := daemon.ListenHosting(time.Now())
	if err != nil {
		return err
	}
	places := &accessFixturePlaces{
		ctx: ctx, dir: dir, logger: slog.New(slog.NewJSONHandler(stderr, nil)),
		keys:      jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: fixtureKeyID, Algorithm: string(jose.ES256)}}},
		places:    map[string]daemon.Service{},
		instances: map[string]*accessInstance{},
		provider: &movedProvider{
			Provider: workspacefake.New(workspace.Capabilities{Egress: true, Stdin: true, Labels: true}),
			phases:   map[workspace.Name]workspace.Phase{}, links: map[workspace.Name]map[string]string{},
		},
	}
	places.maxDials.Store(daemon.DefaultMaxDials)
	started := time.Now().Truncate(time.Second)
	server, err := daemon.NewAccessServer(daemon.AccessOptions{
		Places: places, Origin: origin, Logger: places.logger, Now: places.now,
		MaxDials: func() int { return int(places.maxDials.Load()) },
		Workspaces: daemon.WorkspaceProvider{
			Name: "container", Provider: places.provider, Images: map[string]string{"reference": fixtureImage},
		},
	})
	if err != nil {
		return err
	}
	control, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	for name, content := range map[string][]byte{
		reference.StartedFile:       []byte(strconv.FormatInt(started.Unix(), 10) + "\n"),
		reference.TrustFile:         trust,
		reference.URLFile:           []byte(origin + "\n"),
		reference.ControlFile:       []byte("http://" + control.Addr().String() + "\n"),
		reference.CredentialKeyFile: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	go server.Run(ctx)
	failed := make(chan error, 2)
	go func() { failed <- daemon.Serve(ctx, listener, server) }()
	go func() { failed <- daemon.Serve(ctx, control, places.control()) }()
	if err := json.NewEncoder(stdout).Encode(reference.Ready{BaseURL: origin, TrustFile: filepath.Join(dir, reference.TrustFile)}); err != nil {
		return fmt.Errorf("print the ready line: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// control serves the reference's control protocol.
func (p *accessFixturePlaces) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /fixture", func(w http.ResponseWriter, r *http.Request) {
		var args []string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || len(args) == 0 {
			http.Error(w, "the body is the subcommand and its arguments, as a JSON array", http.StatusBadRequest)
			return
		}
		answer, err := p.run(r.Context(), args[0], args[1:])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if answer == nil {
			answer = struct{}{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	return mux
}

func cannotModel(why string) any { return map[string]string{"cannotModel": why} }

func (p *accessFixturePlaces) run(ctx context.Context, name string, args []string) (any, error) {
	switch name {
	case "bot":
		return p.addBot(args)
	case "instance":
		return p.addInstance(args)
	case "issuer":
		if len(args) == 1 && args[0] == "--off" {
			return nil, nil
		}
		return cannotModel("the daemon has no issuer of session tokens"), nil
	case "max-dials":
		n, err := strconv.Atoi(strings.Join(args, " "))
		if err != nil {
			return nil, err
		}
		return reference.MaxDialsAnswer{Previous: int(p.maxDials.Swap(int64(n)))}, nil
	case "clock":
		if len(args) != 2 || args[0] != "--advance" {
			return nil, errors.New("clock takes --advance DURATION")
		}
		advance, err := time.ParseDuration(args[1])
		p.offset.Add(int64(advance))
		return nil, err
	case "limits":
		return reference.LimitsAnswer{
			BotBurst: daemon.AccessBotBurst, BotEverySeconds: int(daemon.AccessBotEvery / time.Second),
			InstanceBurst: daemon.AccessInstanceBurst, InstanceEverySeconds: int(daemon.AccessInstanceEvery / time.Second),
		}, nil
	case "workspace", "seed", "file", "link", "exists":
		return p.provider.run(ctx, name, args)
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("%s takes arguments", name)
	}
	switch name {
	case "remake", "remove":
		return p.remove(name, args)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	inst, ok := p.instances[args[0]]
	if !ok {
		return nil, errors.New("no such instance")
	}
	switch name {
	case "restart":
		inst.container++
	case "end":
		inst.ended = true
	case "assign", "unassign":
		if len(args) != 2 || !inst.host {
			return nil, fmt.Errorf("%s takes a host INSTANCE and NAME", name)
		}
		if name == "unassign" {
			delete(inst.assigned, args[1])
			return nil, nil
		}
		uid, err := uidOf(p.places[inst.namespace], args[1])
		if err != nil {
			return nil, err
		}
		inst.assigned[args[1]] = uid
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown subcommand %q", name)
	}
	return reference.InstanceAnswer{Instance: args[0]}, nil
}

func uidOf(svc daemon.Service, name string) (string, error) {
	bot, ok, err := svc.AccessBot(name)
	if err == nil && !ok {
		err = errors.New("no such bot")
	}
	return bot.UID, err
}

// place is the namespace's place, made with its WorkspaceClass the first time.
func (p *accessFixturePlaces) place(namespace string) (daemon.Service, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if svc, ok := p.places[namespace]; ok {
		return svc, nil
	}
	svc, err := daemon.NewService(daemon.Options{
		Namespace: namespace, Kind: v1alpha1.PlacePC, StateDir: filepath.Join(p.dir, "places", namespace),
		Logger: p.logger, Now: p.now,
	})
	if err != nil {
		return nil, err
	}
	err = put(svc, v1alpha1.KindWorkspaceClass, fixtureClass, map[string]any{
		"provider": "container", "resources": map[string]any{"cpu": "1", "memory": "1Gi", "disk": "1Gi"},
	})
	if err != nil {
		return nil, err
	}
	go svc.Run(p.ctx)
	p.places[namespace] = svc
	return svc, nil
}

func put(svc daemon.Service, kind, name string, spec map[string]any) error {
	body, err := json.Marshal(map[string]any{
		"apiVersion": declaration.GroupVersion.String(), "kind": kind,
		"metadata": map[string]any{"name": name}, "spec": spec,
	})
	if err != nil {
		return err
	}
	_, _, err = svc.PutObject(kind, name, body, daemon.Precondition{})
	return err
}

type stringFlags []string

func (s *stringFlags) String() string     { return strings.Join(*s, ",") }
func (s *stringFlags) Set(v string) error { *s = append(*s, v); return nil }

// addBot declares the Bot at its namespace's place, replacing one of the name. An attachment the
// place cannot serve names a class it declares none of.
func (p *accessFixturePlaces) addBot(args []string) (any, error) {
	if len(args) < 2 {
		return nil, errors.New("bot takes NAMESPACE NAME")
	}
	flags := flag.NewFlagSet("bot", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var attachments, unsupported, tools, federated, unavailable stringFlags
	flags.Var(&attachments, "attachment", "")
	flags.Var(&unsupported, "unsupported", "")
	flags.Var(&tools, "tool", "")
	flags.Var(&federated, "federated-tool", "")
	flags.Var(&unavailable, "unavailable-tool", "")
	if err := flags.Parse(args[2:]); err != nil {
		return nil, err
	}
	if len(tools)+len(federated)+len(unavailable) > 0 {
		return cannotModel("the daemon holds no view of a Bot's tools"), nil
	}
	namespace, name := args[0], args[1]
	svc, err := p.place(namespace)
	if err != nil {
		return nil, err
	}
	var spaces []any
	for _, a := range attachments {
		spaces = append(spaces, map[string]any{"name": a, "template": map[string]any{"class": fixtureClass, "lifetime": "Bot"}})
	}
	for _, a := range unsupported {
		spaces = append(spaces, map[string]any{"name": a, "template": map[string]any{"class": "absent", "lifetime": "Bot"}})
	}
	_ = svc.DeleteObject(v1alpha1.KindBot, name, "", daemon.Precondition{})
	spec := map[string]any{"persona": map[string]any{"role": "A Bot the fixture places."}, "agent": map[string]any{"harness": "reference"}}
	if spaces != nil {
		spec["workspaces"] = spaces
	}
	if err := put(svc, v1alpha1.KindBot, name, spec); err != nil {
		return nil, err
	}
	uid, err := uidOf(svc, name)
	return reference.BotAnswer{Namespace: namespace, Name: name, UID: uid}, err
}

// remove deletes the Bot, and with remake declares it again. The daemon deletes no gone Bot's
// workspaces yet.
func (p *accessFixturePlaces) remove(name string, args []string) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("%s takes NAMESPACE NAME", name)
	}
	svc, err := p.place(args[0])
	if err != nil {
		return nil, err
	}
	entry, err := svc.Object(v1alpha1.KindBot, args[1])
	if err != nil {
		return nil, err
	}
	if err := svc.DeleteObject(v1alpha1.KindBot, args[1], "", daemon.Precondition{}); err != nil || name == "remove" {
		return nil, err
	}
	var bot declaration.Bot
	if err := json.Unmarshal(entry.Object, &bot); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(bot.Spec)
	if err != nil {
		return nil, err
	}
	var spec map[string]any
	if err := json.Unmarshal(encoded, &spec); err != nil {
		return nil, err
	}
	if err := put(svc, v1alpha1.KindBot, args[1], spec); err != nil {
		return nil, err
	}
	uid, err := uidOf(svc, args[1])
	return reference.BotAnswer{Namespace: args[0], Name: args[1], UID: uid}, err
}

func (p *accessFixturePlaces) addInstance(args []string) (any, error) {
	inst := &accessInstance{assigned: map[string]string{}}
	switch {
	case len(args) == 1 && args[0] == "--no-bot":
	case len(args) == 2 && args[0] == "--host":
		inst.host, inst.namespace = true, args[1]
	case len(args) == 2:
		inst.namespace, inst.bot = args[0], args[1]
	default:
		return nil, errors.New("instance takes NAMESPACE NAME, --no-bot, or --host NAMESPACE")
	}
	if inst.namespace != "" {
		svc, err := p.place(inst.namespace)
		if err != nil {
			return nil, err
		}
		if inst.bot != "" {
			if uid, err := uidOf(svc, inst.bot); err == nil {
				inst.assigned[inst.bot] = uid
			}
		}
	}
	id := newFixtureInstance()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.instances[id] = inst
	return reference.InstanceAnswer{Instance: id}, nil
}

// movedProvider is workspacefake with what the fixture moves behind the server: the phases it does
// not model, a workspace still being deleted, and links, which a write follows none of.
type movedProvider struct {
	*workspacefake.Provider

	mu       sync.Mutex
	phases   map[workspace.Name]workspace.Phase
	deleting sync.Map
	links    map[workspace.Name]map[string]string
}

func (p *movedProvider) Create(ctx context.Context, name workspace.Name, spec workspace.Spec) (workspace.Workspace, bool, error) {
	if _, ok := p.deleting.Load(name); ok {
		return workspace.Workspace{}, false, fmt.Errorf("%w: %s", workspace.ErrDeleting, name)
	}
	ws, created, err := p.Provider.Create(ctx, name, spec)
	return p.phased(ws), created, err
}

func (p *movedProvider) Get(ctx context.Context, name workspace.Name) (workspace.Workspace, error) {
	ws, err := p.Provider.Get(ctx, name)
	return p.phased(ws), err
}

func (p *movedProvider) Stop(ctx context.Context, name workspace.Name, grace time.Duration) (workspace.Workspace, error) {
	p.mu.Lock()
	delete(p.phases, name)
	p.mu.Unlock()
	return p.Provider.Stop(ctx, name, grace)
}

func (p *movedProvider) WriteFile(ctx context.Context, name workspace.Name, path string, content []byte) error {
	p.mu.Lock()
	for i := 1; i < len(path); i++ {
		if path[i] == '/' && p.links[name][path[:i]] != "" {
			p.mu.Unlock()
			return fmt.Errorf("%w: %s passes through a link", workspace.ErrInvalid, path)
		}
	}
	delete(p.links[name], path)
	p.mu.Unlock()
	return p.Provider.WriteFile(ctx, name, path, content)
}

func (p *movedProvider) phased(ws workspace.Workspace) workspace.Workspace {
	p.mu.Lock()
	defer p.mu.Unlock()
	if phase, ok := p.phases[ws.Name]; ok {
		ws.Status.Phase, ws.Status.Reason = phase, "the fixture set it"
	}
	if _, ok := p.deleting.Load(ws.Name); ok {
		ws.Status.Phase = workspace.PhaseStopping
	}
	return ws
}

// run is the fixture's subcommands that move or read a workspace, found by the labels the server
// gives it.
func (p *movedProvider) run(ctx context.Context, name string, args []string) (any, error) {
	want := map[string]int{"workspace": 3, "seed": 4, "file": 3, "link": 4, "exists": 2}[name]
	if len(args) != want {
		return nil, fmt.Errorf("%s takes UID ATTACHMENT and its arguments", name)
	}
	all, err := p.List(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(ws workspace.Workspace) bool {
		return ws.Spec.Labels["bot.garam.sh/bot-uid"] == args[0] && ws.Spec.Labels["bot.garam.sh/attachment"] == args[1]
	})
	if name == "exists" {
		return reference.ExistsAnswer{Exists: i >= 0}, nil
	}
	if i < 0 {
		return nil, errors.New("no such workspace")
	}
	space := all[i].Name
	switch name {
	case "workspace":
		return nil, p.move(ctx, space, args[2])
	case "seed":
		return nil, p.Provider.WriteFile(ctx, space, args[2], []byte(args[3]))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if name == "link" {
		if p.links[space] == nil {
			p.links[space] = map[string]string{}
		}
		p.links[space][args[2]] = args[3]
		return reference.FileAnswer{Exists: true, Link: args[3]}, nil
	}
	if target := p.links[space][args[2]]; target != "" {
		return reference.FileAnswer{Exists: true, Link: target}, nil
	}
	content, err := p.ReadFile(ctx, space, args[2])
	if errors.Is(err, workspace.ErrFileNotFound) {
		return reference.FileAnswer{}, nil
	}
	return reference.FileAnswer{Exists: err == nil, Content: base64.StdEncoding.EncodeToString(content)}, err
}

func (p *movedProvider) move(ctx context.Context, name workspace.Name, to string) error {
	p.mu.Lock()
	delete(p.phases, name)
	p.mu.Unlock()
	p.deleting.Delete(name)
	var err error
	switch to {
	case "--stopped":
		_, err = p.Provider.Stop(ctx, name, 0)
	case "--running":
		_, err = p.Start(ctx, name)
	case "--failed", "--pending":
		p.mu.Lock()
		p.phases[name] = workspace.Phase(strings.TrimPrefix(to, "--"))
		p.mu.Unlock()
	case "--deleting":
		p.deleting.Store(name, true)
	default:
		err = errors.New("workspace takes --stopped, --failed, --pending, --deleting or --running")
	}
	return err
}

var _ daemon.AccessPlaces = (*accessFixturePlaces)(nil)
