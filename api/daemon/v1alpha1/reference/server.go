package reference

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
)

// The reference's bounds and lifetimes.
const (
	// maxWaiters bounds the changes requests held at once (WATCH-7).
	maxWaiters = 64
	// registrationLife is how long a registration stays Pending (REG-3), and registrationKept how
	// long one in a final state is kept (REG-6).
	registrationLife = time.Hour
	registrationKept = 24 * time.Hour
	// maxToken bounds a registration's token (REG-1).
	maxToken = 4096
	// maxCredentialLife bounds a credential's life (CRED-2).
	maxCredentialLife = time.Hour
)

// Options configure a Server.
type Options struct {
	// Namespace is the one namespace the place holds; "default" where empty.
	Namespace string
	// Kind is the place's kind; v1alpha1.PlacePC where empty.
	Kind string
	// Admitted are the uids T-4 admits.
	Admitted []int
	// Owner is the place owner's uid, whose account alone reaches a login (T-5); -1 where none.
	Owner int
	// Now is the clock; time.Now where nil.
	Now func() time.Time
}

// Server serves daemon v1alpha1 from memory, for a fixture place with no host child and no providers.
// What a daemon keeps across a restart (DMN-4) the Server keeps across Restart.
type Server struct {
	opts    Options
	placeID string

	mu      sync.Mutex
	boot    string
	seq     uint64
	changes map[changeKey]uint64
	wake    chan struct{}
	waiters int

	host          v1alpha1.Host
	objects       map[string]*object
	stopped       map[string]bool
	stopping      map[string]bool
	activity      map[string]*v1alpha1.Activity
	workspaces    map[string]v1alpha1.Workspace
	bindings      map[string]v1alpha1.Binding
	registrations map[string]*registration
	logins        map[string]*login
	key           *ecdsa.PrivateKey
	kid           string
}

// changeKey is one resource of the watch feed.
type changeKey struct{ typ, key string }

// object is one stored object, its status written.
type object struct {
	kind, name string
	value      manifest.Object
	spec       []byte
	origin     v1alpha1.Origin
	owner      string
	revision   string
}

// registration is one registration and, while it is Pending, its token.
type registration struct {
	v1alpha1.Registration
	token string
}

// New returns a Server, started.
func New(opts Options) *Server {
	if opts.Namespace == "" {
		opts.Namespace = "default"
	}
	if opts.Kind == "" {
		opts.Kind = v1alpha1.PlacePC
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Server{
		opts:       opts,
		placeID:    newUUID(),
		objects:    map[string]*object{},
		stopped:    map[string]bool{},
		stopping:   map[string]bool{},
		workspaces: map[string]v1alpha1.Workspace{},
		bindings:   map[string]v1alpha1.Binding{},
		logins:     map[string]*login{},
	}
	checked := s.now()
	s.logins[LoginHarness] = &login{Login: v1alpha1.Login{Harness: LoginHarness, State: v1alpha1.LoginMissing, CheckedAt: &checked}}
	s.start()
	return s
}

// start begins a start of the daemon: a new boot, so every cursor before it expires (WATCH-5), new
// signing keys (CRED-3), no registrations (REG-6), no login session (LOGIN-9), and a new instance of
// the host child.
func (s *Server) start() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	s.key, s.kid = key, randomHex(8)
	s.boot, s.seq = randomHex(8), 0
	s.changes = map[changeKey]uint64{}
	s.wake = make(chan struct{})
	s.registrations = map[string]*registration{}
	s.activity = map[string]*v1alpha1.Activity{}
	for _, l := range s.logins {
		l.Session, l.code = nil, ""
	}
	for name := range s.stopping {
		s.completeStopLocked(name)
	}
	s.host = v1alpha1.Host{State: v1alpha1.HostRunning, Instance: newUUID(), Since: s.opts.Now().UTC().Truncate(time.Second)}
}

// Restart is a restart of the daemon, as DMN-4 and the routes see one.
func (s *Server) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.wake)
	s.start()
}

// changed records a change of one resource and wakes every changes request. s.mu is held.
func (s *Server) changed(typ, key string) {
	s.seq++
	s.changes[changeKey{typ, key}] = s.seq
	close(s.wake)
	s.wake = make(chan struct{})
}

// Handler serves the API. Every request is refused unless its connection's peer, read by
// v1alpha1.ConnContext, is one of Options.Admitted (T-4).
func (s *Server) Handler() http.Handler { return s.handler(s.opts.Admitted, s.opts.Owner) }

// handler serves the API to the peers of admitted, with a login the place owner's alone (T-5).
func (s *Server) handler(admitted []int, owner int) http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, methods map[string]http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			h, ok := methods[r.Method]
			if !ok {
				fail(w, http.StatusMethodNotAllowed, v1alpha1.ErrInvalidRequest, r.Method+" is not a method of "+r.URL.Path)
				return
			}
			h(w, r)
		})
	}
	p := v1alpha1.Prefix
	route(v1alpha1.VersionsPath, map[string]http.HandlerFunc{http.MethodGet: s.versions})
	route(p+"/place", map[string]http.HandlerFunc{http.MethodGet: s.place})
	route(p+"/objects", map[string]http.HandlerFunc{http.MethodGet: s.listObjects})
	route(p+"/objects/{kind}", map[string]http.HandlerFunc{http.MethodGet: s.listObjects})
	route(p+"/objects/{kind}/{name}", map[string]http.HandlerFunc{
		http.MethodGet: s.getObject, http.MethodPut: s.putObject, http.MethodDelete: s.deleteObject,
	})
	route(p+"/objects/Bot/{name}/stop", map[string]http.HandlerFunc{http.MethodPost: s.stopper(true)})
	route(p+"/objects/Bot/{name}/activity", map[string]http.HandlerFunc{http.MethodGet: s.getActivity})
	route(p+"/objects/Bot/{name}/start", map[string]http.HandlerFunc{http.MethodPost: s.stopper(false)})
	route(p+"/workspaces", map[string]http.HandlerFunc{http.MethodGet: s.listWorkspaces})
	route(p+"/workspaces/{name}", map[string]http.HandlerFunc{http.MethodGet: s.getWorkspace})
	route(p+"/bindings", map[string]http.HandlerFunc{http.MethodGet: s.listBindings})
	route(p+"/bindings/{name}", map[string]http.HandlerFunc{
		http.MethodGet: s.getBinding, http.MethodPut: s.putBinding, http.MethodDelete: s.deleteBinding,
	})
	route(p+"/registrations", map[string]http.HandlerFunc{http.MethodGet: s.listRegistrations, http.MethodPost: s.createRegistration})
	route(p+"/registrations/{id}", map[string]http.HandlerFunc{http.MethodGet: s.getRegistration})
	route(p+"/registrations/{id}/claim", map[string]http.HandlerFunc{http.MethodPost: s.claim})
	route(p+"/registrations/{id}/report", map[string]http.HandlerFunc{http.MethodPost: s.report})
	route(p+"/logins", map[string]http.HandlerFunc{http.MethodGet: ownerOnly(owner, s.listLogins)})
	route(p+"/logins/{harness}", map[string]http.HandlerFunc{http.MethodGet: ownerOnly(owner, s.getLogin)})
	route(p+"/logins/{harness}/session", map[string]http.HandlerFunc{http.MethodPost: ownerOnly(owner, s.startSession), http.MethodDelete: ownerOnly(owner, s.cancelSession)})
	route(p+"/logins/{harness}/session/code", map[string]http.HandlerFunc{http.MethodPost: ownerOnly(owner, s.answerCode)})
	route(p+"/credentials/jwks", map[string]http.HandlerFunc{http.MethodGet: s.jwks})
	route(p+"/state", map[string]http.HandlerFunc{http.MethodGet: func(w http.ResponseWriter, r *http.Request) { s.state(w, r, owner) }})
	route(p+"/changes", map[string]http.HandlerFunc{http.MethodGet: func(w http.ResponseWriter, r *http.Request) { s.watch(w, r, owner) }})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such path: "+r.URL.Path)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), admitted) {
			w.Header().Set("Connection", "close")
			fail(w, http.StatusForbidden, v1alpha1.ErrForbiddenPeer, "the peer's uid is not admitted")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, v1alpha1.MaxBody)
		mux.ServeHTTP(w, r)
	})
}

// ownerOnly serves h to the place owner's own account alone: a login is the owner's, and any other
// admitted peer, a controller's connector included, is refused (T-5).
func ownerOnly(owner int, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), []int{owner}) {
			fail(w, http.StatusForbidden, v1alpha1.ErrLoginForbidden, "the login is the place owner's")
			return
		}
		h(w, r)
	}
}

func (s *Server) versions(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, v1alpha1.Versions{
		Versions: []v1alpha1.ServedVersion{{Version: v1alpha1.Version, SpecRelease: v1alpha1.SpecRelease}},
		Daemon:   v1alpha1.DaemonInfo{Version: "reference"},
		Declaration: v1alpha1.DeclarationInfo{Versions: []v1alpha1.ServedVersion{
			{Version: declaration.GroupVersion.Version, SpecRelease: declaration.SpecRelease},
		}},
	})
}

// placeLocked is the place's answer. s.mu is held.
func (s *Server) placeLocked() v1alpha1.Place {
	return v1alpha1.Place{
		ID: s.placeID, Kind: s.opts.Kind, Namespace: s.opts.Namespace,
		Providers: []v1alpha1.Provider{}, Host: s.host,
	}
}

func (s *Server) place(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, s.placeLocked())
}

// entry is an object's answer (OBJ-1). s.mu is held.
func (s *Server) entry(o *object) v1alpha1.Entry {
	value, err := json.Marshal(o.value)
	if err != nil {
		panic(err)
	}
	e := v1alpha1.Entry{Object: value, Origin: o.origin, Owner: o.owner, Revision: o.revision}
	if o.kind == v1alpha1.KindBot {
		e.Stopped, e.Stopping = s.stopped[o.name], s.stopping[o.name]
		activity := s.activityLocked(o.name)
		e.Activity = &activity
		if bot, ok := o.value.(*declaration.Bot); ok {
			e.AuthKind = s.authKindLocked(bot)
		}
	}
	return e
}

// authKindLocked is how a Bot reaches its model (OBJ-9): the place's login where the place keeps a
// login for the Bot's harness, and the model gateway otherwise. s.mu is held.
func (s *Server) authKindLocked(bot *declaration.Bot) string {
	if _, ok := s.logins[bot.Spec.Agent.Harness]; ok {
		return v1alpha1.AuthKindSubscription
	}
	return v1alpha1.AuthKindAPIKey
}

// entriesLocked answers the objects of kind, or of every kind where kind is empty, sorted by kind and
// then name. s.mu is held.
func (s *Server) entriesLocked(kind string) []v1alpha1.Entry {
	s.ageActivityLocked()
	keys := slices.Sorted(maps.Keys(s.objects))
	entries := []v1alpha1.Entry{}
	for _, k := range keys {
		if o := s.objects[k]; kind == "" || o.kind == kind {
			entries = append(entries, s.entry(o))
		}
	}
	return entries
}

func validKind(kind string) bool { return slices.Contains(v1alpha1.Kinds, kind) }

func (s *Server) listObjects(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != "" && !validKind(kind) {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, kind+" is not a kind of interface 1")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Entry]{Items: s.entriesLocked(kind)})
}

func (s *Server) getObject(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageActivityLocked()
	o, ok := s.objects[r.PathValue("kind")+"/"+r.PathValue("name")]
	if !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such object")
		return
	}
	answer(w, http.StatusOK, s.entry(o))
}

// errStatus is a refusal of a write, with its status and code.
type errStatus struct {
	status  int
	code    string
	message string
}

func (e *errStatus) Error() string { return e.message }

func refuse(status int, code, format string, args ...any) error {
	return &errStatus{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

// failWith answers err: an errStatus as it says, a body past MaxBody as 413, and anything else as 400.
func failWith(w http.ResponseWriter, err error) {
	var refusal *errStatus
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &refusal):
		fail(w, refusal.status, refusal.code, refusal.message)
	case errors.As(err, &tooLarge):
		fail(w, http.StatusRequestEntityTooLarge, v1alpha1.ErrRequestTooLarge, "the body is larger than 1 MiB")
	default:
		fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, err.Error())
	}
}

// admit parses data as one object of interface 1 for the place (OBJ-3, OBJ-4). s.mu is held.
func (s *Server) admit(data []byte) (*object, error) {
	var head struct {
		Metadata struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(data, &head)
	if ns := head.Metadata.Namespace; ns != "" && ns != s.opts.Namespace {
		return nil, refuse(http.StatusConflict, v1alpha1.ErrNamespaceMismatch, "the place's namespace is %s, not %s", s.opts.Namespace, ns)
	}
	value, err := manifest.Parse(data)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, v1alpha1.ErrInvalidObject, "%v", err)
	}
	owner := value.GetLabels()[declaration.LabelManagedBy]
	if owner == "" {
		owner = v1alpha1.OwnerCluster
	}
	if _, bound := s.bindings[owner]; owner != v1alpha1.OwnerCluster && !bound {
		return nil, refuse(http.StatusConflict, v1alpha1.ErrUnknownBinding, "no binding is named %s", owner)
	}
	var whole struct {
		Spec json.RawMessage `json:"spec"`
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(encoded, &whole); err != nil {
		return nil, err
	}
	value.SetNamespace(s.opts.Namespace)
	return &object{
		kind: value.GetObjectKind().GroupVersionKind().Kind, name: value.GetName(), value: value,
		spec: whole.Spec, owner: owner,
	}, nil
}

// store keeps o in the place of what was stored at its key, with its generation (DMN-1) and status.
// s.mu is held.
func (s *Server) store(o *object) {
	key := o.kind + "/" + o.name
	generation := int64(1)
	if old, ok := s.objects[key]; ok {
		generation = old.value.GetGeneration()
		if !bytes.Equal(old.spec, o.spec) {
			generation++
		}
	}
	o.value.SetGeneration(generation)
	s.objects[key] = o
	s.writeStatus(o)
}

// writeStatus writes o's status and records the change. A Bot's Available condition is Stopped where
// its flag is set (STOP-3), and Starting otherwise: the reference runs no host child to report it
// (DMN-2). s.mu is held.
func (s *Server) writeStatus(o *object) {
	if bot, ok := o.value.(*declaration.Bot); ok {
		condition := metav1.Condition{
			Type: v1alpha1.ConditionAvailable, Status: metav1.ConditionFalse, Reason: "Starting",
			Message: "the reference daemon runs no host child", ObservedGeneration: bot.Generation,
		}
		if s.stopped[bot.Name] {
			condition.Reason, condition.Message = v1alpha1.ReasonStopped, "stopped through the daemon's local API"
		}
		meta.SetStatusCondition(&bot.Status.Conditions, condition)
		bot.Status.ObservedGeneration = bot.Generation
	}
	s.changed(v1alpha1.ChangeObject, o.kind+"/"+o.name)
	o.revision = strconv.FormatUint(s.seq, 10)
}

// precondition holds OBJ-7 against what is stored at a key, present or not.
func precondition(r *http.Request, revision string, present bool) error {
	if match := r.Header.Get("If-Match"); match != "" && (!present || strings.Trim(match, `"`) != revision) {
		return refuse(http.StatusPreconditionFailed, v1alpha1.ErrPreconditionFailed, "the revision is not %s", match)
	}
	if r.Header.Get("If-None-Match") == "*" && present {
		return refuse(http.StatusPreconditionFailed, v1alpha1.ErrPreconditionFailed, "it exists")
	}
	return nil
}

func (s *Server) putObject(w http.ResponseWriter, r *http.Request) {
	kind, name := r.PathValue("kind"), r.PathValue("name")
	if !validKind(kind) {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, kind+" is not a kind of interface 1")
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		failWith(w, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.admit(data)
	if err == nil && (o.kind != kind || o.name != name) {
		err = refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "the body is %s/%s, not %s/%s", o.kind, o.name, kind, name)
	}
	old, present := s.objects[kind+"/"+name]
	if err == nil && present {
		switch {
		case old.origin == v1alpha1.OriginFile:
			err = refuse(http.StatusForbidden, v1alpha1.ErrReadOnly, "the object is read from a file")
		case old.owner != o.owner:
			err = refuse(http.StatusConflict, v1alpha1.ErrOwnerConflict, "the object is %s's, not %s's", old.owner, o.owner)
		}
	}
	if err == nil {
		err = precondition(r, revisionOf(old), present)
	}
	if err != nil {
		failWith(w, err)
		return
	}
	o.origin = v1alpha1.OriginAPI
	s.store(o)
	status := http.StatusOK
	if !present {
		status = http.StatusCreated
	}
	answer(w, status, s.entry(o))
}

func revisionOf(o *object) string {
	if o == nil {
		return ""
	}
	return o.revision
}

func (s *Server) deleteObject(w http.ResponseWriter, r *http.Request) {
	kind, name := r.PathValue("kind"), r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	o, present := s.objects[kind+"/"+name]
	var err error
	switch {
	case !present:
		err = refuse(http.StatusNotFound, v1alpha1.ErrNotFound, "no such object")
	case o.origin == v1alpha1.OriginFile:
		err = refuse(http.StatusForbidden, v1alpha1.ErrReadOnly, "the object is read from a file")
	case r.URL.Query().Has("owner") && r.URL.Query().Get("owner") != o.owner:
		err = refuse(http.StatusConflict, v1alpha1.ErrOwnerConflict, "the object is %s's", o.owner)
	default:
		err = precondition(r, o.revision, true)
	}
	if err != nil {
		failWith(w, err)
		return
	}
	delete(s.objects, kind+"/"+name)
	if kind == v1alpha1.KindBot {
		delete(s.stopped, name)
		delete(s.stopping, name)
		delete(s.activity, name)
	}
	s.changed(v1alpha1.ChangeObject, kind+"/"+name)
	w.WriteHeader(http.StatusNoContent)
}

// stopper sets (stop) or clears a Bot's stop flag (STOP-1), at once or after the current task
// (STOP-5 to STOP-9).
func (s *Server) stopper(stop bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		mode := v1alpha1.StopNow
		if stop && r.URL.Query().Has("mode") {
			mode = r.URL.Query().Get("mode")
		}
		if mode != v1alpha1.StopNow && mode != v1alpha1.StopAfterCurrent {
			fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "mode is now or after-current")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		o, ok := s.objects[v1alpha1.KindBot+"/"+name]
		if !ok {
			fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such Bot")
			return
		}
		switch {
		case !stop:
			if s.stopped[name] || s.stopping[name] {
				delete(s.stopped, name)
				delete(s.stopping, name)
				s.writeStatus(o)
			}
		case s.stopped[name]:
		case mode == v1alpha1.StopAfterCurrent && s.activityLocked(name).Current != nil:
			if !s.stopping[name] {
				s.stopping[name] = true
				s.writeStatus(o)
			}
		default:
			s.endTaskLocked(name, v1alpha1.OutcomeCancelled, nil)
			s.completeStopLocked(name)
		}
		s.ageActivityLocked()
		answer(w, http.StatusOK, s.entry(o))
	}
}

// completeStopLocked sets a Bot's stop flag and ends its pending stop. s.mu is held.
func (s *Server) completeStopLocked(name string) {
	delete(s.stopping, name)
	s.stopped[name] = true
	if o, ok := s.objects[v1alpha1.KindBot+"/"+name]; ok {
		s.writeStatus(o)
	}
}

// AddFile places one object of origin file, as the daemon reads it from its declarations directory.
// A file's object takes the place of an API's at the same key (OBJ-6).
func (s *Server) AddFile(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.admit(data)
	if err != nil {
		return err
	}
	o.origin = v1alpha1.OriginFile
	s.store(o)
	return nil
}

func (s *Server) listWorkspaces(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Workspace]{Items: s.workspacesLocked()})
}

func (s *Server) workspacesLocked() []v1alpha1.Workspace {
	items := []v1alpha1.Workspace{}
	for _, name := range slices.Sorted(maps.Keys(s.workspaces)) {
		items = append(items, s.workspaces[name])
	}
	return items
}

func (s *Server) getWorkspace(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, ok := s.workspaces[r.PathValue("name")]
	if !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such workspace")
		return
	}
	answer(w, http.StatusOK, ws)
}

// PutWorkspace places a workspace, as the daemon makes one through interface 3 (WS-1).
func (s *Server) PutWorkspace(ws v1alpha1.Workspace) error {
	if len(validation.IsDNS1123Label(ws.Name)) > 0 || ws.Phase == "" {
		return errors.New("a workspace needs a DNS label as its name, and a phase")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaces[ws.Name] = ws
	s.changed(v1alpha1.ChangeWorkspace, ws.Name)
	return nil
}

// DeleteWorkspace removes a workspace.
func (s *Server) DeleteWorkspace(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[name]; ok {
		delete(s.workspaces, name)
		s.changed(v1alpha1.ChangeWorkspace, name)
	}
}

// checkBinding holds BIND-1's members.
func checkBinding(b v1alpha1.Binding) error {
	if len(validation.IsDNS1123Label(b.Name)) > 0 || b.Name == v1alpha1.OwnerCluster {
		return refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "a binding's name is a DNS label and not %q", v1alpha1.OwnerCluster)
	}
	if b.BotTokenURL == "" || b.Trust == "" {
		return refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "a binding names botTokenUrl and trust")
	}
	for _, raw := range []string{b.BotTokenURL, b.MessageSourceURL, b.ToolBrokerURL} {
		if u, err := url.Parse(raw); raw != "" && (err != nil || !u.IsAbs()) {
			return refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "%q is not an absolute URL", raw)
		}
	}
	if len(b.MessageJWKS) > 0 {
		var set jose.JSONWebKeySet
		if err := json.Unmarshal(b.MessageJWKS, &set); err != nil {
			return refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "messageJwks is not a JWKS: %v", err)
		}
	}
	return nil
}

func (s *Server) listBindings(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Binding]{Items: s.bindingsLocked()})
}

func (s *Server) bindingsLocked() []v1alpha1.Binding {
	items := []v1alpha1.Binding{}
	for _, name := range slices.Sorted(maps.Keys(s.bindings)) {
		items = append(items, s.bindings[name])
	}
	return items
}

func (s *Server) getBinding(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bindings[r.PathValue("name")]
	if !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such binding")
		return
	}
	answer(w, http.StatusOK, b)
}

func (s *Server) putBinding(w http.ResponseWriter, r *http.Request) {
	var b v1alpha1.Binding
	if err := decode(r, &b); err != nil {
		failWith(w, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := checkBinding(b)
	if err == nil && b.Name != r.PathValue("name") {
		err = refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "the body names %s", b.Name)
	}
	old, present := s.bindings[r.PathValue("name")]
	if err == nil && present && old.Origin == v1alpha1.OriginFile {
		err = refuse(http.StatusForbidden, v1alpha1.ErrReadOnly, "the binding is the daemon's configuration's")
	}
	if err == nil {
		err = precondition(r, old.Revision, present)
	}
	if err != nil {
		failWith(w, err)
		return
	}
	b.Origin = v1alpha1.OriginAPI
	s.putBindingLocked(b)
	status := http.StatusOK
	if !present {
		status = http.StatusCreated
	}
	answer(w, status, s.bindings[b.Name])
}

func (s *Server) putBindingLocked(b v1alpha1.Binding) {
	s.changed(v1alpha1.ChangeBinding, b.Name)
	b.Revision = strconv.FormatUint(s.seq, 10)
	s.bindings[b.Name] = b
}

func (s *Server) deleteBinding(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	b, present := s.bindings[name]
	var err error
	switch {
	case !present:
		err = refuse(http.StatusNotFound, v1alpha1.ErrNotFound, "no such binding")
	case b.Origin == v1alpha1.OriginFile:
		err = refuse(http.StatusForbidden, v1alpha1.ErrReadOnly, "the binding is the daemon's configuration's")
	case slices.ContainsFunc(slices.Collect(maps.Values(s.objects)), func(o *object) bool { return o.owner == name }):
		err = refuse(http.StatusConflict, v1alpha1.ErrOwnerConflict, "an object names %s as its owner", name)
	default:
		err = precondition(r, b.Revision, true)
	}
	if err != nil {
		failWith(w, err)
		return
	}
	delete(s.bindings, name)
	s.changed(v1alpha1.ChangeBinding, name)
	w.WriteHeader(http.StatusNoContent)
}

// AddFileBinding places a binding of origin file, as the daemon reads one from its configuration.
func (s *Server) AddFileBinding(b v1alpha1.Binding) error {
	if err := checkBinding(b); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b.Origin = v1alpha1.OriginFile
	s.putBindingLocked(b)
	return nil
}

// ageRegistrations expires a Pending registration past its life (REG-3) and removes one kept past its
// final state's time (REG-6). s.mu is held.
func (s *Server) ageRegistrations() {
	now := s.opts.Now()
	for id, reg := range s.registrations {
		switch reg.State {
		case v1alpha1.RegistrationPending:
			if now.Sub(reg.CreatedAt) > registrationLife {
				reg.State, reg.token, reg.UpdatedAt = v1alpha1.RegistrationExpired, "", now.UTC()
				s.changed(v1alpha1.ChangeRegistration, id)
			}
		case v1alpha1.RegistrationClaimed:
		default:
			if now.Sub(reg.UpdatedAt) > registrationKept {
				delete(s.registrations, id)
				s.changed(v1alpha1.ChangeRegistration, id)
			}
		}
	}
}

func (s *Server) registrationsLocked() []v1alpha1.Registration {
	s.ageRegistrations()
	items := []v1alpha1.Registration{}
	for _, id := range slices.Sorted(maps.Keys(s.registrations)) {
		items = append(items, s.registrations[id].Registration)
	}
	return items
}

func (s *Server) listRegistrations(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Registration]{Items: s.registrationsLocked()})
}

func (s *Server) getRegistration(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrations()
	reg, ok := s.registrations[r.PathValue("id")]
	if !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such registration")
		return
	}
	answer(w, http.StatusOK, reg.Registration)
}

func (s *Server) createRegistration(w http.ResponseWriter, r *http.Request) {
	var create v1alpha1.NewRegistration
	if err := decode(r, &create); err != nil {
		failWith(w, err)
		return
	}
	if len(validation.IsDNS1123Label(create.Controller)) > 0 || create.Token == "" || len(create.Token) > maxToken {
		fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "a registration names a controller by a DNS label, and a token of 1 to 4096 bytes")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	reg := &registration{token: create.Token, Registration: v1alpha1.Registration{
		ID: newUUID(), Controller: create.Controller, State: v1alpha1.RegistrationPending, CreatedAt: now, UpdatedAt: now,
	}}
	s.registrations[reg.ID] = reg
	s.changed(v1alpha1.ChangeRegistration, reg.ID)
	answer(w, http.StatusCreated, reg.Registration)
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrations()
	reg, ok := s.registrations[r.PathValue("id")]
	switch {
	case !ok:
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such registration")
	case reg.State != v1alpha1.RegistrationPending:
		fail(w, http.StatusConflict, v1alpha1.ErrAlreadyClaimed, "the registration is "+reg.State)
	default:
		token := reg.token
		reg.token, reg.State, reg.UpdatedAt = "", v1alpha1.RegistrationClaimed, s.opts.Now().UTC()
		s.changed(v1alpha1.ChangeRegistration, reg.ID)
		answer(w, http.StatusOK, v1alpha1.Claimed{Token: token})
	}
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	var report v1alpha1.Report
	if err := decode(r, &report); err != nil {
		failWith(w, err)
		return
	}
	if report.State != v1alpha1.RegistrationRegistered && report.State != v1alpha1.RegistrationFailed {
		fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "a report's state is Registered or Failed")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrations()
	reg, ok := s.registrations[r.PathValue("id")]
	switch {
	case !ok:
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such registration")
	case reg.State != v1alpha1.RegistrationClaimed:
		fail(w, http.StatusConflict, v1alpha1.ErrAlreadyClaimed, "the registration is "+reg.State)
	default:
		reg.State, reg.Message, reg.UpdatedAt = report.State, report.Message, s.opts.Now().UTC()
		s.changed(v1alpha1.ChangeRegistration, reg.ID)
		answer(w, http.StatusOK, reg.Registration)
	}
}

func (s *Server) jwks(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: &s.key.PublicKey, KeyID: s.kid, Algorithm: string(jose.ES256), Use: "sig"},
	}})
}

// Credential issues a place credential of one audience to the host child's instance, living life
// (CRED-2).
func (s *Server) Credential(audience string, life time.Duration) (string, error) {
	if audience == "" || life <= 0 || life > maxCredentialLife {
		return "", errors.New("a credential has one audience and lives at most an hour")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: s.key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), s.kid))
	if err != nil {
		return "", err
	}
	now := s.opts.Now()
	return jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: v1alpha1.IssuerPrefix + s.placeID, Subject: s.host.Instance, Audience: jwt.Audience{audience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(life)), ID: randomHex(16),
	}).Serialize()
}

// cursor is the cursor of the current position. s.mu is held.
func (s *Server) cursor() string { return s.boot + "." + strconv.FormatUint(s.seq, 10) }

func (s *Server) state(w http.ResponseWriter, r *http.Request, owner int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageActivityLocked()
	registrations := s.registrationsLocked()
	logins := s.loginsLocked()
	if !v1alpha1.Admitted(r.Context(), []int{owner}) {
		logins = []v1alpha1.Login{}
	}
	answer(w, http.StatusOK, v1alpha1.State{
		Place: s.placeLocked(), Objects: s.entriesLocked(""), Workspaces: s.workspacesLocked(),
		Bindings: s.bindingsLocked(), Registrations: registrations, Logins: logins, Cursor: s.cursor(),
	})
}

// valueLocked is a resource's value as state answers it, and false where it is deleted. s.mu is held.
func (s *Server) valueLocked(k changeKey) (any, bool) {
	switch k.typ {
	case v1alpha1.ChangePlace:
		return s.placeLocked(), true
	case v1alpha1.ChangeObject:
		o, ok := s.objects[k.key]
		if !ok {
			return nil, false
		}
		return s.entry(o), true
	case v1alpha1.ChangeWorkspace:
		ws, ok := s.workspaces[k.key]
		return ws, ok
	case v1alpha1.ChangeBinding:
		b, ok := s.bindings[k.key]
		return b, ok
	case v1alpha1.ChangeLogin:
		l, ok := s.logins[k.key]
		if !ok {
			return nil, false
		}
		return l.Login, true
	default:
		reg, ok := s.registrations[k.key]
		if !ok {
			return nil, false
		}
		return reg.Registration, true
	}
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request, owner int) {
	query := r.URL.Query()
	boot, position, found := strings.Cut(query.Get("after"), ".")
	after, err := strconv.ParseUint(position, 10, 64)
	if !found || err != nil {
		fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "after is a cursor an answer gave")
		return
	}
	wait := v1alpha1.MaxWait
	if raw := query.Get("wait"); raw != "" {
		if wait, err = strconv.Atoi(raw); err != nil || wait < 0 || wait > v1alpha1.MaxWait {
			fail(w, http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "wait is from 0 to 50")
			return
		}
	}
	deadline := time.NewTimer(time.Duration(wait) * time.Second)
	defer deadline.Stop()
	ownerSees := v1alpha1.Admitted(r.Context(), []int{owner})
	s.mu.Lock()
	if s.waiters >= maxWaiters {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, v1alpha1.ErrTooManyRequests, "too many changes requests are held")
		return
	}
	s.waiters++
	defer func() { s.mu.Lock(); s.waiters--; s.mu.Unlock() }()
	for {
		s.ageRegistrations()
		s.ageActivityLocked()
		if boot != s.boot || after > s.seq {
			s.mu.Unlock()
			fail(w, http.StatusGone, v1alpha1.ErrCursorExpired, "the cursor is of another start of the daemon")
			return
		}
		var changes []v1alpha1.Change
		for _, k := range slices.SortedFunc(maps.Keys(s.changes), func(a, b changeKey) int {
			return cmp.Compare(s.changes[a], s.changes[b])
		}) {
			if s.changes[k] <= after {
				continue
			}
			if k.typ == v1alpha1.ChangeLogin && !ownerSees {
				continue
			}
			change := v1alpha1.Change{Type: k.typ, Key: k.key}
			if value, ok := s.valueLocked(k); ok {
				change.Value, _ = json.Marshal(value)
			} else {
				change.Deleted = true
			}
			changes = append(changes, change)
		}
		wake := s.wake
		if len(changes) > 0 {
			answerChanges(w, s.cursor(), changes)
			s.mu.Unlock()
			return
		}
		cursor := s.cursor()
		s.mu.Unlock()
		select {
		case <-wake:
		case <-deadline.C:
			answerChanges(w, cursor, []v1alpha1.Change{})
			return
		case <-r.Context().Done():
			return
		}
		s.mu.Lock()
	}
}

func answerChanges(w http.ResponseWriter, cursor string, changes []v1alpha1.Change) {
	answer(w, http.StatusOK, v1alpha1.Changes{Cursor: cursor, Changes: changes})
}

// decode reads a JSON body into v, ignoring members it does not know (T-6).
func decode(r *http.Request, v any) error {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return refuse(http.StatusBadRequest, v1alpha1.ErrInvalidRequest, "the body is not JSON: %v", err)
	}
	return nil
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	answer(w, status, v1alpha1.Error{Error: code, Message: message})
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// newUUID is a random RFC 9562 version 4 UUID.
func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Serve serves h on listener, each request carrying its connection's peer (T-4), until ctx ends.
func Serve(ctx context.Context, listener net.Listener, h http.Handler) error {
	server := &http.Server{Handler: h, ConnContext: v1alpha1.ConnContext, ReadHeaderTimeout: 10 * time.Second}
	stopped := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stopped()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
