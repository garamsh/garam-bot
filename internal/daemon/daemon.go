package daemon

import (
	"errors"
	"log/slog"
	"net/netip"
	"time"
)

// Options configure a Service.
type Options struct {
	// Namespace is the one namespace the place holds, a DNS label; "default" where empty.
	Namespace string
	// Kind is the place's kind, v1alpha1.PlacePC or v1alpha1.PlaceNaruHost; PlacePC where empty.
	Kind string
	// StateDir is the directory the place is kept in across restarts (DMN-4). Only the daemon's
	// account may read it.
	StateDir string
	// DeclarationsDir holds the objects of origin file, one per file (DMN-5). A missing directory
	// holds none.
	DeclarationsDir string
	// BindingsDir holds the bindings of origin file, one JSON binding per .json file (BIND-3). A
	// missing directory holds none.
	BindingsDir string
	// Version is the daemon's build, as discovery answers it (VER-2).
	Version string
	// Logger receives what the place reports; slog.Default() where nil.
	Logger *slog.Logger
	// Now is the clock; time.Now where nil.
	Now func() time.Time
	// WorkspaceNetwork is whether the place's workspace provider has its network on. Where it is, a
	// Bot that declares permissions.egress has its workspace narrowed to the hosts it names: the
	// daemon resolves them and writes the addresses the place's rule allows into the spec (NET-1). A
	// Bot that declares none has its workspace from a provider with no network.
	WorkspaceNetwork bool
	// EgressResolver resolves a declared egress host to its addresses; the host's own resolver where
	// nil. The conformance fixture names a stand-in, so no test reaches DNS.
	EgressResolver func(host string) ([]netip.Addr, error)
	// WorkspaceProviderName is the name of the workspace provider the daemon links, as a
	// WorkspaceClass names it; empty where it links none, and then no Bot has a workspace from it.
	WorkspaceProviderName string
	// WorkspaceImages is the image of each harness's workspaces, as the provider runs them; a Bot
	// whose harness has none has no workspace from it.
	WorkspaceImages map[string]string
	// LoginHarnesses are the harnesses whose login the place keeps, each with its check of the store,
	// its authenticated call and its sign-in run (LOGIN-1). Empty, the place keeps no login.
	LoginHarnesses []LoginHarness
	// LoginOwners are the uids the place names as its login's (T-5). Empty, no peer reaches a login.
	LoginOwners []int
	// LoginChecks verifies each login at the daemon's start, checks its store every CheckEvery and
	// verifies it again as LOGIN-2 says. The conformance fixture leaves it off and drives the state
	// itself, since it keeps a stand-in for the harness.
	LoginChecks bool
}

// Precondition is a write's OBJ-7 headers.
type Precondition struct {
	// IfMatch is the revision the resource must have, without quotes; empty for none.
	IfMatch string
	// IfNoneMatch makes a write create-only (If-None-Match: *).
	IfNoneMatch bool
}

// The refusals of the place's operations, each wrapped with the reason it names.
var (
	ErrNotFound           = errors.New("not found")
	ErrInvalidRequest     = errors.New("invalid request")
	ErrInvalidObject      = errors.New("invalid object")
	ErrReadOnly           = errors.New("read only")
	ErrOwnerConflict      = errors.New("owner conflict")
	ErrAlreadyClaimed     = errors.New("already claimed")
	ErrUnknownBinding     = errors.New("unknown binding")
	ErrNamespaceMismatch  = errors.New("namespace mismatch")
	ErrCursorExpired      = errors.New("cursor expired")
	ErrPreconditionFailed = errors.New("precondition failed")
	ErrTooManyRequests    = errors.New("too many requests")
	ErrLoginInProgress    = errors.New("login in progress")
	ErrLoginNotWaiting    = errors.New("login not waiting")
	// ErrNotKept is a write the state directory did not take; the place is as it was before it.
	ErrNotKept = errors.New("not kept")
	// ErrNoHost is a credential asked for while no host child runs to name as its subject.
	ErrNoHost = errors.New("no host child runs")
)
