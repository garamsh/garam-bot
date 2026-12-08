// Package v1alpha1 is version v1alpha1 of garam-bot's daemon local API, interface 12: how a program on
// the same computer reads and drives garam-bot daemon's place over a Unix socket. These are its names,
// its wire types and the socket rules every server applies (Listen, PeerUID). README.md beside this
// file is the normative specification.
package v1alpha1

import "time"

// SpecRelease is the release of this version's specification that this package implements (VER-1).
const SpecRelease = "0.4.0"

// Version is this version's name, as discovery answers it (VER-2).
const Version = "v1alpha1"

const (
	// DefaultSocket is the socket's path where none is configured (T-2).
	DefaultSocket = "/run/garam-bot-daemon/api.sock"
	// SocketEnv is the environment variable a client takes the socket's path from (T-2).
	SocketEnv = "GARAM_BOT_DAEMON_SOCKET"
	// VersionsPath is discovery's path, the same in every version (VER-2).
	VersionsPath = "/daemon/versions"
	// Prefix begins every other path of this version (T-6).
	Prefix = "/daemon/v1alpha1"
	// MaxBody is the largest request body a server must read (T-7).
	MaxBody = 1 << 20
	// MaxWait is the longest wait a changes request may ask for, and its default (WATCH-4).
	MaxWait = 50
)

// The kinds of interface 1 the objects routes take.
const (
	KindBot            = "Bot"
	KindWorkspace      = "Workspace"
	KindWorkspaceClass = "WorkspaceClass"
	KindBotPool        = "BotPool"
)

// Kinds are the kinds the objects routes take, in the order a list sorts them.
var Kinds = []string{KindBot, KindBotPool, KindWorkspace, KindWorkspaceClass}

// OwnerCluster is the owner of the place's own object (interface 1 OWN-1), never a binding's name.
const OwnerCluster = "cluster"

// Origin is where an object or a binding came from.
type Origin string

const (
	// OriginAPI is a resource written through this API.
	OriginAPI Origin = "api"
	// OriginFile is a resource read from the daemon's declarations directory or configuration.
	OriginFile Origin = "file"
)

// The error codes of T-8's table.
const (
	ErrInvalidRequest         = "invalid_request"
	ErrInvalidObject          = "invalid_object"
	ErrForbiddenPeer          = "forbidden_peer"
	ErrReadOnly               = "read_only"
	ErrNotFound               = "not_found"
	ErrOwnerConflict          = "owner_conflict"
	ErrAlreadyClaimed         = "already_claimed"
	ErrUnknownBinding         = "unknown_binding"
	ErrNamespaceMismatch      = "namespace_mismatch"
	ErrCursorExpired          = "cursor_expired"
	ErrPreconditionFailed     = "precondition_failed"
	ErrRequestTooLarge        = "request_too_large"
	ErrTooManyRequests        = "too_many_requests"
	ErrTemporarilyUnavailable = "temporarily_unavailable"
	ErrLoginInProgress        = "login_in_progress"
	ErrLoginNotWaiting        = "login_not_waiting"
	ErrLoginForbidden         = "login_forbidden"
)

// ConditionAvailable is a Bot's condition that STA-2 of interface 1 sets, and ReasonStopped the reason
// a stopped Bot carries (STOP-3).
const (
	ConditionAvailable = "Available"
	ReasonStopped      = "Stopped"
)

// A finished task's outcomes (ACT-4). The enumeration is open (VER-5).
const (
	OutcomeDone      = "done"
	OutcomeFailed    = "failed"
	OutcomeCancelled = "cancelled"
)

// The modes of a stop (STOP-5).
const (
	StopNow          = "now"
	StopAfterCurrent = "after-current"
)

// The bounds of a Bot's activity (ACT-3 to ACT-5).
const (
	MaxSummary   = 200
	MaxLinks     = 10
	MaxLinkURL   = 2048
	MaxFinished  = 200
	FinishedKept = 24 * time.Hour
)

// The registration states (REG-1). The enumeration is open (VER-5).
const (
	RegistrationPending    = "Pending"
	RegistrationClaimed    = "Claimed"
	RegistrationRegistered = "Registered"
	RegistrationFailed     = "Failed"
	RegistrationExpired    = "Expired"
)

// The change types of the watch feed (WATCH-2). The enumeration is open (VER-5).
const (
	ChangePlace        = "place"
	ChangeObject       = "object"
	ChangeWorkspace    = "workspace"
	ChangeBinding      = "binding"
	ChangeRegistration = "registration"
	ChangeLogin        = "login"
)

// The states of a login (LOGIN-2). The enumeration is open (VER-5).
const (
	LoginLoggedIn = "loggedIn"
	LoginMissing  = "missing"
	LoginExpired  = "expired"
	LoginUnknown  = "unknown"
)

// The auth kinds of a Bot (OBJ-9). The enumeration is open (VER-5).
const (
	AuthKindSubscription = "subscription"
	AuthKindAPIKey       = "apiKey"
)

// The states of a login session (LOGIN-3). The enumeration is open (VER-5).
const (
	SessionStarting       = "starting"
	SessionWaitingForCode = "waitingForCode"
	SessionVerifying      = "verifying"
	SessionSucceeded      = "succeeded"
	SessionFailed         = "failed"
	SessionCancelled      = "cancelled"
	SessionExpired        = "expired"
)

// The bounds of a login session (LOGIN-4 to LOGIN-8).
const (
	// MaxLoginURL bounds a session's url (LOGIN-5).
	MaxLoginURL = 4096
	// MaxLoginCode bounds a session's code (LOGIN-6).
	MaxLoginCode = 1024
	// SessionHeld is the longest a start or a code is held for its answer (LOGIN-4, LOGIN-6).
	SessionHeld = 60 * time.Second
	// CodeWait is how long a session waits for its code (LOGIN-8).
	CodeWait = 10 * time.Minute
	// CheckEvery is the longest between two checks of a login (LOGIN-2).
	CheckEvery = 15 * time.Minute
)

// IssuerPrefix begins a place credential's iss, which ends in the place's id (CRED-2).
const IssuerPrefix = "urn:garam-bot:place:"
