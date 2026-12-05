package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// tickInterval is how often Run re-reads the directories and ages what ages: it bounds how long a
// file's change (DMN-5) and an expiry (REG-3) take to reach the watch feed.
const tickInterval = time.Second

// Service is the place interface 12 serves.
type Service interface {
	// Versions is discovery's answer (VER-2).
	Versions() v1alpha1.Versions
	// Place is the place's answer (PLACE-1).
	Place() v1alpha1.Place

	// Objects lists the objects of kind, or of every kind where kind is empty (OBJ-1).
	Objects(kind string) ([]v1alpha1.Entry, error)
	// Object is one object (OBJ-1).
	Object(kind, name string) (v1alpha1.Entry, error)
	// PutObject creates or replaces an object of origin api from its file form (OBJ-2 to OBJ-7), and
	// reports whether it created it.
	PutObject(kind, name string, body []byte, pre Precondition) (v1alpha1.Entry, bool, error)
	// DeleteObject deletes an object of origin api (OBJ-5 to OBJ-8). A non-empty owner must be its.
	DeleteObject(kind, name, owner string, pre Precondition) error
	// SetStopped sets or clears a Bot's stop flag (STOP-1).
	SetStopped(name string, stopped bool) (v1alpha1.Entry, error)
	// StopAfterCurrent stops a Bot once its task in hand ends (STOP-5).
	StopAfterCurrent(name string) (v1alpha1.Entry, error)
	// Activity is a Bot's activity (ACT-2).
	Activity(name string) (v1alpha1.Activity, error)

	// Assignment is what the host child runs (interface 9's ASSIGN-1), and a channel that closes on
	// the next change of the place.
	Assignment() (hosting.Assignment, <-chan struct{})
	// ReportAvailability takes the host instance's report of one Bot (interface 9's REP-1).
	ReportAvailability(instance, bot string, report hosting.Report) error
	// ReportTask takes the host instance's report of one Bot's task (interface 9's TASK-1).
	ReportTask(instance, bot, id string, task hosting.Task) error

	// Workspaces lists the place's workspaces (WS-1).
	Workspaces() []v1alpha1.Workspace
	// Workspace is one workspace (WS-1).
	Workspace(name string) (v1alpha1.Workspace, error)

	// Bindings lists the controller bindings (BIND-1).
	Bindings() []v1alpha1.Binding
	// Binding is one binding (BIND-1).
	Binding(name string) (v1alpha1.Binding, error)
	// PutBinding creates or replaces a binding of origin api (BIND-2), and reports whether it created
	// it.
	PutBinding(name string, b v1alpha1.Binding, pre Precondition) (v1alpha1.Binding, bool, error)
	// DeleteBinding deletes a binding of origin api no object names as its owner (BIND-3, BIND-4).
	DeleteBinding(name string, pre Precondition) error

	// Registrations lists the registrations, without their tokens (REG-1).
	Registrations() []v1alpha1.Registration
	// Registration is one registration.
	Registration(id string) (v1alpha1.Registration, error)
	// CreateRegistration holds a controller's token for its connector to claim (REG-1).
	CreateRegistration(create v1alpha1.NewRegistration) (v1alpha1.Registration, error)
	// Claim answers a Pending registration's token once (REG-4).
	Claim(id string) (v1alpha1.Claimed, error)
	// Report records a claimed registration's outcome (REG-5).
	Report(id string, report v1alpha1.Report) (v1alpha1.Registration, error)

	// JWKS is the keys the place's credentials are signed with (CRED-1).
	JWKS() jose.JSONWebKeySet
	// Credential issues a place credential of one audience to the host child's instance (CRED-2).
	Credential(audience string, life time.Duration) (string, error)

	// State is the whole place in one snapshot (WATCH-1).
	State() v1alpha1.State
	// Changes answers the changes after a cursor, waiting up to wait for one (WATCH-2 to WATCH-7).
	Changes(ctx context.Context, after string, wait time.Duration) (v1alpha1.Changes, error)

	// PutWorkspace records a workspace the daemon made through interface 3 (WS-1).
	PutWorkspace(ws v1alpha1.Workspace) error
	// RemoveWorkspace forgets a workspace.
	RemoveWorkspace(name string)
	// AccessBot is a Bot the host child is assigned, as interface 7's server reads it, and false for
	// one it is not assigned.
	AccessBot(name string) (AccessBot, bool, error)
	// WorkspaceClass is the spec of the place's WorkspaceClass name.
	WorkspaceClass(name string) (declaration.WorkspaceClassSpec, bool)
	// SetProvider records a workspace provider the daemon links, and whether it answers (PLACE-1).
	SetProvider(provider v1alpha1.Provider)
	// SetHost records the host child's state and, while one runs, its instance (PLACE-1).
	SetHost(state, instance, message string)
	// HostTerminated records a host child that ended on its own, as failed. reason is its termination
	// reason, empty where it gave none (DMN-2).
	HostTerminated(reason, message string)
	// Rescan reads the declarations and bindings directories again (DMN-5).
	Rescan()

	// Run re-reads the directories, ages the registrations and replaces the signing key until ctx
	// ends.
	Run(ctx context.Context)
}

// service is the place in memory, kept in its state directory across restarts (DMN-4).
//
// Every write that DMN-4 keeps is made in memory, saved, and undone where the save fails, so the
// place never answers what the directory does not hold. A revision and a cursor carry the start that
// made them, so neither survives a restart.
type service struct {
	opts    Options
	log     *slog.Logger
	placeID string

	mu      sync.Mutex
	boot    string
	seq     uint64
	changes map[changeKey]changeMark
	purged  uint64
	wake    chan struct{}
	waiters int

	host     v1alpha1.Host
	objects  map[string]*object
	stops    map[string]stop
	reports  map[string]report
	activity map[string]*activity
	// hostEnded is set while a host child that ran no longer does, and hostReason holds the
	// termination reason it gave.
	hostEnded     bool
	hostReason    string
	workspaces    map[string]v1alpha1.Workspace
	botUIDs       map[string]string
	providers     map[string]v1alpha1.Provider
	bindings      map[string]v1alpha1.Binding
	registrations map[string]*registration
	keys          []*signingKey
	scanned       scanned
}

// changeKey is one resource of the watch feed.
type changeKey struct{ typ, key string }

// changeMark is where and when a resource last changed.
type changeMark struct {
	seq uint64
	at  time.Time
}

// object is one stored object, its status written.
type object struct {
	kind, name string
	value      manifest.Object
	spec       []byte
	// source is the object's file form as it was written or read, which persistence keeps.
	source   []byte
	origin   v1alpha1.Origin
	owner    string
	revision string
}

func (o *object) key() string { return o.kind + "/" + o.name }

// NewService reads the place from opts' directories and returns it, started. It refuses a state
// directory another account may read.
func NewService(opts Options) (Service, error) {
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if errs := validation.IsDNS1123Label(opts.Namespace); len(errs) > 0 {
		return nil, fmt.Errorf("namespace %q: %v", opts.Namespace, errs)
	}
	if opts.Kind == "" {
		opts.Kind = v1alpha1.PlacePC
	}
	if !slices.Contains([]string{v1alpha1.PlacePC, v1alpha1.PlaceNaruHost}, opts.Kind) {
		return nil, fmt.Errorf("place kind %q: want %s or %s", opts.Kind, v1alpha1.PlacePC, v1alpha1.PlaceNaruHost)
	}
	if opts.StateDir == "" {
		return nil, errors.New("a state directory is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &service{
		opts:          opts,
		log:           opts.Logger,
		objects:       map[string]*object{},
		stops:         map[string]stop{},
		reports:       map[string]report{},
		activity:      map[string]*activity{},
		workspaces:    map[string]v1alpha1.Workspace{},
		botUIDs:       map[string]string{},
		providers:     map[string]v1alpha1.Provider{},
		bindings:      map[string]v1alpha1.Binding{},
		registrations: map[string]*registration{},
		changes:       map[changeKey]changeMark{},
		wake:          make(chan struct{}),
	}
	if err := s.start(); err != nil {
		return nil, err
	}
	return s, nil
}

// start begins a start of the daemon: a new boot, so every cursor and revision before it expires
// (WATCH-5), a new signing key (CRED-3), no registrations (REG-6) and no host child running. It then reads
// what DMN-4 kept, under the directories' objects and bindings (OBJ-6, BIND-3).
func (s *service) start() error {
	s.boot = randomHex(8)
	key, err := newSigningKey(s.opts.Now())
	if err != nil {
		return err
	}
	s.keys = []*signingKey{key}
	s.host = v1alpha1.Host{
		State: v1alpha1.HostStopped, Since: s.opts.Now().UTC().Truncate(time.Second),
		Message: "the host child has not started",
	}
	kept, err := s.load()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.placeID = kept.PlaceID; s.placeID == "" {
		s.placeID = newUUID()
	}
	dropped := s.scanBindingsLocked()
	dropped = s.restoreBindingsLocked(kept.Bindings) || dropped
	dropped = s.scanDeclarationsLocked() || dropped
	dropped = s.restoreObjectsLocked(kept.Objects) || dropped
	dropped = s.restoreStoppedLocked(kept.Stopped) || dropped
	for name, uid := range kept.BotUIDs {
		if _, ok := s.objects[v1alpha1.KindBot+"/"+name]; ok {
			s.botUIDs[name] = uid
		}
	}
	if kept.PlaceID == "" || dropped {
		if err := s.saveLocked(); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) Run(ctx context.Context) {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Rescan()
			s.mu.Lock()
			s.ageRegistrationsLocked()
			s.rotateKeysLocked()
			s.purgeChangesLocked()
			s.ageLocked()
			s.mu.Unlock()
		}
	}
}

// changed records a change of one resource and wakes every changes request. s.mu is held.
func (s *service) changed(typ, key string) {
	s.seq++
	s.changes[changeKey{typ, key}] = changeMark{seq: s.seq, at: s.opts.Now()}
	close(s.wake)
	s.wake = make(chan struct{})
}

// position is the current position: a revision as OBJ-1 makes one, and a cursor's tail. s.mu is
// held.
func (s *service) position() string { return s.boot + "." + strconv.FormatUint(s.seq, 10) }
