package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// NewHandler serves svc as interface 12 to the peers whose uids admitted lists at each request, read by
// v1alpha1.ConnContext (T-4). The login routes and the login data in state and changes are served to
// the uids owners names alone (T-5). It is the one place a refusal of svc becomes a status and a code
// (T-8). It logs each request's method, route and status, and never a body (DMN-6).
func NewHandler(svc Service, admitted func() []int, owners []int, logger *slog.Logger) http.Handler {
	h := &handler{svc: svc, owners: owners, log: logger}
	mux := http.NewServeMux()
	route := func(pattern string, methods map[string]http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			serve, ok := methods[r.Method]
			if !ok {
				h.fail(w, r, fmt.Errorf("%w: %s is not a method of %s", ErrInvalidRequest, r.Method, r.URL.Path))
				return
			}
			serve(w, r)
		})
	}
	p := v1alpha1.Prefix
	route(v1alpha1.VersionsPath, map[string]http.HandlerFunc{http.MethodGet: h.versions})
	route(p+"/place", map[string]http.HandlerFunc{http.MethodGet: h.place})
	route(p+"/objects", map[string]http.HandlerFunc{http.MethodGet: h.listObjects})
	route(p+"/objects/{kind}", map[string]http.HandlerFunc{http.MethodGet: h.listObjects})
	route(p+"/objects/{kind}/{name}", map[string]http.HandlerFunc{
		http.MethodGet: h.getObject, http.MethodPut: h.putObject, http.MethodDelete: h.deleteObject,
	})
	route(p+"/objects/Bot/{name}/stop", map[string]http.HandlerFunc{http.MethodPost: h.stop})
	route(p+"/objects/Bot/{name}/start", map[string]http.HandlerFunc{http.MethodPost: h.start})
	route(p+"/objects/Bot/{name}/activity", map[string]http.HandlerFunc{http.MethodGet: h.activity})
	route(p+"/workspaces", map[string]http.HandlerFunc{http.MethodGet: h.listWorkspaces})
	route(p+"/workspaces/{name}", map[string]http.HandlerFunc{http.MethodGet: h.getWorkspace})
	route(p+"/bindings", map[string]http.HandlerFunc{http.MethodGet: h.listBindings})
	route(p+"/bindings/{name}", map[string]http.HandlerFunc{
		http.MethodGet: h.getBinding, http.MethodPut: h.putBinding, http.MethodDelete: h.deleteBinding,
	})
	route(p+"/registrations", map[string]http.HandlerFunc{http.MethodGet: h.listRegistrations, http.MethodPost: h.createRegistration})
	route(p+"/registrations/{id}", map[string]http.HandlerFunc{http.MethodGet: h.getRegistration})
	route(p+"/registrations/{id}/claim", map[string]http.HandlerFunc{http.MethodPost: h.claim})
	route(p+"/registrations/{id}/report", map[string]http.HandlerFunc{http.MethodPost: h.report})
	route(p+"/logins", map[string]http.HandlerFunc{http.MethodGet: h.ownerOnly(owners, h.listLogins)})
	route(p+"/logins/{harness}", map[string]http.HandlerFunc{http.MethodGet: h.ownerOnly(owners, h.getLogin)})
	route(p+"/logins/{harness}/session", map[string]http.HandlerFunc{
		http.MethodPost: h.ownerOnly(owners, h.startLogin), http.MethodDelete: h.ownerOnly(owners, h.cancelLogin),
	})
	route(p+"/logins/{harness}/session/code", map[string]http.HandlerFunc{http.MethodPost: h.ownerOnly(owners, h.answerLoginCode)})
	route(p+"/credentials/jwks", map[string]http.HandlerFunc{http.MethodGet: h.jwks})
	route(p+"/state", map[string]http.HandlerFunc{http.MethodGet: h.state})
	route(p+"/changes", map[string]http.HandlerFunc{http.MethodGet: h.changes})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h.fail(w, r, fmt.Errorf("%w: no such path: %s", ErrNotFound, r.URL.Path))
	})
	return h.logged(h.recovering(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), admitted()) {
			w.Header().Set("Connection", "close")
			answer(w, http.StatusForbidden, v1alpha1.Error{Error: v1alpha1.ErrForbiddenPeer, Message: "the peer's uid is not admitted"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, v1alpha1.MaxBody)
		mux.ServeHTTP(w, r)
	})))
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

type handler struct {
	svc Service
	// owners are the uids the place names as its login's (T-5).
	owners []int
	log    *slog.Logger
}

// traceKey is the context key a request's trace_id is kept under.
type traceKey struct{}

// recorder keeps the status an answer began with.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Hijack takes the connection over, which an upgrade does.
func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the connection cannot be taken over")
	}
	r.status = http.StatusSwitchingProtocols
	return hijacker.Hijack()
}

// logged logs each request at Debug, and one answered 5xx at Error, with a trace_id made for it.
func (h *handler) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace := newUUID()
		rec := &recorder{ResponseWriter: w}
		// The mux sets the route on the request it is handed, this copy.
		r = r.WithContext(context.WithValue(r.Context(), traceKey{}, trace))
		next.ServeHTTP(rec, r)
		level := slog.LevelDebug
		if rec.status >= http.StatusInternalServerError {
			level = slog.LevelError
		}
		h.log.Log(r.Context(), level, "daemon API request", "trace_id", trace, "method", r.Method,
			"route", r.Pattern, "status", rec.status)
	})
}

// recovering answers a failure of the daemon's own 500 temporarily_unavailable, the only code T-8 gives the server, and breaks off an
// answer already begun.
func (h *handler) recovering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w}
		defer func() {
			v := recover()
			switch {
			case v == nil:
			case v == http.ErrAbortHandler:
				panic(v)
			case rec.status != 0:
				h.log.Error("the daemon failed while it answered", "trace_id", traceOf(r), "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				panic(http.ErrAbortHandler)
			default:
				h.log.Error("the daemon failed", "trace_id", traceOf(r), "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				answer(w, http.StatusInternalServerError, v1alpha1.Error{Error: v1alpha1.ErrTemporarilyUnavailable, Message: "the daemon failed"})
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

func traceOf(r *http.Request) string {
	trace, _ := r.Context().Value(traceKey{}).(string)
	return trace
}

// refusal is one sentinel's status and code (T-8).
type refusal struct {
	sentinel error
	status   int
	code     string
}

var refusals = []refusal{
	{ErrInvalidRequest, http.StatusBadRequest, v1alpha1.ErrInvalidRequest},
	{ErrInvalidObject, http.StatusBadRequest, v1alpha1.ErrInvalidObject},
	{ErrReadOnly, http.StatusForbidden, v1alpha1.ErrReadOnly},
	{ErrNotFound, http.StatusNotFound, v1alpha1.ErrNotFound},
	{ErrOwnerConflict, http.StatusConflict, v1alpha1.ErrOwnerConflict},
	{ErrAlreadyClaimed, http.StatusConflict, v1alpha1.ErrAlreadyClaimed},
	{ErrUnknownBinding, http.StatusConflict, v1alpha1.ErrUnknownBinding},
	{ErrNamespaceMismatch, http.StatusConflict, v1alpha1.ErrNamespaceMismatch},
	{ErrCursorExpired, http.StatusGone, v1alpha1.ErrCursorExpired},
	{ErrPreconditionFailed, http.StatusPreconditionFailed, v1alpha1.ErrPreconditionFailed},
	{ErrTooManyRequests, http.StatusTooManyRequests, v1alpha1.ErrTooManyRequests},
	{ErrNotKept, http.StatusServiceUnavailable, v1alpha1.ErrTemporarilyUnavailable},
	{ErrLoginInProgress, http.StatusConflict, v1alpha1.ErrLoginInProgress},
	{ErrLoginNotWaiting, http.StatusConflict, v1alpha1.ErrLoginNotWaiting},
}

// fail answers err with its status and code. A body past MaxBody is 413 (T-7), a failure of no
// refusal's 500, and 429 and 503 carry a Retry-After (T-9). The error is logged with the request's
// trace_id where it is the daemon's own.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		answer(w, http.StatusRequestEntityTooLarge, v1alpha1.Error{Error: v1alpha1.ErrRequestTooLarge, Message: "the body is larger than 1 MiB"})
		return
	}
	status, code := http.StatusInternalServerError, v1alpha1.ErrTemporarilyUnavailable
	for _, ref := range refusals {
		if errors.Is(err, ref.sentinel) {
			status, code = ref.status, ref.code
			break
		}
	}
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	message := err.Error()
	if status >= http.StatusInternalServerError {
		h.log.Error("the daemon did not take a request", "trace_id", traceOf(r), "route", r.Pattern, "error", err)
		message = "the daemon could not take the request"
	}
	answer(w, status, v1alpha1.Error{Error: code, Message: message})
}

// precondition reads OBJ-7's headers.
func precondition(r *http.Request) Precondition {
	return Precondition{
		IfMatch:     strings.Trim(r.Header.Get("If-Match"), `"`),
		IfNoneMatch: r.Header.Get("If-None-Match") == "*",
	}
}

// decode reads a JSON body into v, ignoring members it does not know (T-6).
func decode(r *http.Request, v any) error {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: the body is not JSON: %v", ErrInvalidRequest, err)
	}
	return nil
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// created is 201 for a write that created its resource, 200 for one that replaced it (OBJ-2).
func created(isNew bool) int {
	if isNew {
		return http.StatusCreated
	}
	return http.StatusOK
}

func (h *handler) versions(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, h.svc.Versions())
}

func (h *handler) place(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, h.svc.Place())
}

func (h *handler) listObjects(w http.ResponseWriter, r *http.Request) {
	entries, err := h.svc.Objects(r.PathValue("kind"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Entry]{Items: entries})
}

func (h *handler) getObject(w http.ResponseWriter, r *http.Request) {
	entry, err := h.svc.Object(r.PathValue("kind"), r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, entry)
}

func (h *handler) putObject(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	entry, isNew, err := h.svc.PutObject(r.PathValue("kind"), r.PathValue("name"), body, precondition(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, created(isNew), entry)
}

func (h *handler) deleteObject(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteObject(r.PathValue("kind"), r.PathValue("name"), r.URL.Query().Get("owner"), precondition(r)); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stop stops a Bot, now or after its task in hand (STOP-1, STOP-5).
func (h *handler) stop(w http.ResponseWriter, r *http.Request) {
	var entry v1alpha1.Entry
	var err error
	switch mode := r.URL.Query().Get("mode"); {
	case !r.URL.Query().Has("mode") || mode == v1alpha1.StopNow:
		entry, err = h.svc.SetStopped(r.PathValue("name"), true)
	case mode == v1alpha1.StopAfterCurrent:
		entry, err = h.svc.StopAfterCurrent(r.PathValue("name"))
	default:
		err = fmt.Errorf("%w: mode is %s or %s", ErrInvalidRequest, v1alpha1.StopNow, v1alpha1.StopAfterCurrent)
	}
	h.entry(w, r, entry, err)
}

// start clears a Bot's stop flag and ends a pending stop (STOP-1, STOP-8).
func (h *handler) start(w http.ResponseWriter, r *http.Request) {
	entry, err := h.svc.SetStopped(r.PathValue("name"), false)
	h.entry(w, r, entry, err)
}

func (h *handler) entry(w http.ResponseWriter, r *http.Request, entry v1alpha1.Entry, err error) {
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, entry)
}

func (h *handler) activity(w http.ResponseWriter, r *http.Request) {
	activity, err := h.svc.Activity(r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, activity)
}

func (h *handler) listWorkspaces(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Workspace]{Items: h.svc.Workspaces()})
}

func (h *handler) getWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, err := h.svc.Workspace(r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, ws)
}

func (h *handler) listBindings(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Binding]{Items: h.svc.Bindings()})
}

func (h *handler) getBinding(w http.ResponseWriter, r *http.Request) {
	b, err := h.svc.Binding(r.PathValue("name"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, b)
}

func (h *handler) putBinding(w http.ResponseWriter, r *http.Request) {
	var b v1alpha1.Binding
	if err := decode(r, &b); err != nil {
		h.fail(w, r, err)
		return
	}
	put, isNew, err := h.svc.PutBinding(r.PathValue("name"), b, precondition(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, created(isNew), put)
}

func (h *handler) deleteBinding(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteBinding(r.PathValue("name"), precondition(r)); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) listRegistrations(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Registration]{Items: h.svc.Registrations()})
}

func (h *handler) getRegistration(w http.ResponseWriter, r *http.Request) {
	reg, err := h.svc.Registration(r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, reg)
}

func (h *handler) createRegistration(w http.ResponseWriter, r *http.Request) {
	var create v1alpha1.NewRegistration
	if err := decode(r, &create); err != nil {
		h.fail(w, r, err)
		return
	}
	reg, err := h.svc.CreateRegistration(create)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusCreated, reg)
}

func (h *handler) claim(w http.ResponseWriter, r *http.Request) {
	claimed, err := h.svc.Claim(r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, claimed)
}

func (h *handler) report(w http.ResponseWriter, r *http.Request) {
	var report v1alpha1.Report
	if err := decode(r, &report); err != nil {
		h.fail(w, r, err)
		return
	}
	reg, err := h.svc.Report(r.PathValue("id"), report)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, reg)
}

// ownerOnly serves h to the uids the place names as its login's: a login is the owner's, and any
// other admitted peer, a controller's connector included, is refused (T-5, CLI-11).
func (h *handler) ownerOnly(owners []int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !v1alpha1.Admitted(r.Context(), owners) {
			answer(w, http.StatusForbidden, v1alpha1.Error{Error: v1alpha1.ErrLoginForbidden, Message: "the login is the place owner's"})
			return
		}
		next(w, r)
	}
}

func (h *handler) listLogins(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, v1alpha1.List[v1alpha1.Login]{Items: h.svc.Logins()})
}

func (h *handler) getLogin(w http.ResponseWriter, r *http.Request) {
	l, err := h.svc.Login(r.PathValue("harness"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, l)
}

// startLogin starts a session and answers 201 with the login and its new session (LOGIN-4).
func (h *handler) startLogin(w http.ResponseWriter, r *http.Request) {
	l, err := h.svc.StartLogin(r.Context(), r.PathValue("harness"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusCreated, l)
}

// answerLoginCode hands the harness the person's code (LOGIN-6).
func (h *handler) answerLoginCode(w http.ResponseWriter, r *http.Request) {
	var body v1alpha1.LoginCode
	if err := decode(r, &body); err != nil {
		h.fail(w, r, err)
		return
	}
	l, err := h.svc.AnswerLoginCode(r.Context(), r.PathValue("harness"), body.ID, body.Code)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, l)
}

// cancelLogin ends a running session (LOGIN-8).
func (h *handler) cancelLogin(w http.ResponseWriter, r *http.Request) {
	l, err := h.svc.CancelLogin(r.PathValue("harness"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, l)
}

func (h *handler) jwks(w http.ResponseWriter, _ *http.Request) {
	answer(w, http.StatusOK, h.svc.JWKS())
}

func (h *handler) state(w http.ResponseWriter, r *http.Request) {
	answer(w, http.StatusOK, h.svc.State(v1alpha1.Admitted(r.Context(), h.owners)))
}

func (h *handler) changes(w http.ResponseWriter, r *http.Request) {
	wait := v1alpha1.MaxWait
	if raw := r.URL.Query().Get("wait"); raw != "" {
		var err error
		if wait, err = strconv.Atoi(raw); err != nil || wait < 0 || wait > v1alpha1.MaxWait {
			h.fail(w, r, fmt.Errorf("%w: wait is from 0 to %d", ErrInvalidRequest, v1alpha1.MaxWait))
			return
		}
	}
	changes, err := h.svc.Changes(r.Context(), r.URL.Query().Get("after"), time.Duration(wait)*time.Second, v1alpha1.Admitted(r.Context(), h.owners))
	if errors.Is(err, r.Context().Err()) && r.Context().Err() != nil {
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	answer(w, http.StatusOK, changes)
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
