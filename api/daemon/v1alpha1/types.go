package v1alpha1

import (
	"encoding/json"
	"time"
)

// Error is an error answer's body (T-8).
type Error struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// Versions is discovery's answer (VER-2).
type Versions struct {
	Versions    []ServedVersion `json:"versions"`
	Daemon      DaemonInfo      `json:"daemon"`
	Declaration DeclarationInfo `json:"declaration"`
}

// ServedVersion is one version a daemon serves, of this API or of interface 1, and its release.
type ServedVersion struct {
	Version     string `json:"version"`
	SpecRelease string `json:"specRelease"`
}

// DaemonInfo is the daemon's own build.
type DaemonInfo struct {
	Version string `json:"version"`
}

// DeclarationInfo is interface 1 as the daemon reads it (VER-4).
type DeclarationInfo struct {
	Versions []ServedVersion `json:"versions"`
}

// Place is the place's answer (PLACE-1).
type Place struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Namespace string     `json:"namespace"`
	Providers []Provider `json:"providers"`
	Host      Host       `json:"host"`
}

// The place kinds. The enumeration is open (VER-5).
const (
	PlacePC       = "pc"
	PlaceNaruHost = "naruHost"
)

// Provider is one interface 3 provider of the place.
type Provider struct {
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
}

// Host is the host child as the place answers it.
type Host struct {
	State    string    `json:"state"`
	Instance string    `json:"instance,omitempty"`
	Since    time.Time `json:"since"`
	Message  string    `json:"message,omitempty"`
}

// The host child's states. The enumeration is open (VER-5).
const (
	HostStarting = "starting"
	HostRunning  = "running"
	HostStopped  = "stopped"
	HostFailed   = "failed"
)

// Entry is one object as a read answers it (OBJ-1). Object is interface 1's file form, kept as raw
// JSON so a client reads members newer than its types.
type Entry struct {
	Object   json.RawMessage `json:"object"`
	Origin   Origin          `json:"origin"`
	Owner    string          `json:"owner"`
	Revision string          `json:"revision"`
	Stopped  bool            `json:"stopped,omitempty"`
	// Stopping and Activity are a Bot's alone, since release 0.2.0.
	Stopping bool      `json:"stopping,omitempty"`
	Activity *Activity `json:"activity,omitempty"`
	// AuthKind is a Bot's alone, since release 0.4.0 (OBJ-9).
	AuthKind string `json:"authKind,omitempty"`
}

// Workspace is one workspace of the place (WS-1).
type Workspace struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Class    string `json:"class,omitempty"`
	Phase    string `json:"phase"`
	Reason   string `json:"reason,omitempty"`
	For      Ref    `json:"for"`
	Holder   string `json:"holder,omitempty"`
}

// Ref names an object by kind and name.
type Ref struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Binding is one controller binding (BIND-1).
type Binding struct {
	Name             string          `json:"name"`
	BotTokenURL      string          `json:"botTokenUrl"`
	MessageSourceURL string          `json:"messageSourceUrl,omitempty"`
	Trust            string          `json:"trust"`
	MessageJWKS      json.RawMessage `json:"messageJwks,omitempty"`
	ToolBrokerURL    string          `json:"toolBrokerUrl,omitempty"`
	Origin           Origin          `json:"origin,omitempty"`
	Revision         string          `json:"revision,omitempty"`
}

// NewRegistration is a registration's create (REG-1).
type NewRegistration struct {
	Controller string `json:"controller"`
	Token      string `json:"token"`
}

// Registration is a registration as every answer but a claim's carries it, without its token (REG-1).
type Registration struct {
	ID         string    `json:"id"`
	Controller string    `json:"controller"`
	State      string    `json:"state"`
	Message    string    `json:"message,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Claimed is a first claim's answer, the one answer that carries the token (REG-4).
type Claimed struct {
	Token string `json:"token"`
}

// Report is a connector's report of a claimed registration (REG-5).
type Report struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// Login is a harness's login at the place (LOGIN-1). No member carries a credential (LOGIN-7).
type Login struct {
	Harness   string        `json:"harness"`
	State     string        `json:"state"`
	Account   string        `json:"account,omitempty"`
	CheckedAt *time.Time    `json:"checkedAt,omitempty"`
	Message   string        `json:"message,omitempty"`
	Session   *LoginSession `json:"session,omitempty"`
}

// LoginSession is one sign-in to a harness, the latest of its login (LOGIN-3).
type LoginSession struct {
	ID        string     `json:"id"`
	State     string     `json:"state"`
	URL       string     `json:"url,omitempty"`
	Message   string     `json:"message,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// LoginCode is the body that answers a session with the code the person pasted (LOGIN-6).
type LoginCode struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// List is a list's answer.
type List[T any] struct {
	Items []T `json:"items"`
}

// State is the whole place in one snapshot (WATCH-1).
type State struct {
	Place         Place          `json:"place"`
	Objects       []Entry        `json:"objects"`
	Workspaces    []Workspace    `json:"workspaces"`
	Bindings      []Binding      `json:"bindings"`
	Registrations []Registration `json:"registrations"`
	Logins        []Login        `json:"logins"`
	Cursor        string         `json:"cursor"`
}

// Changes is a changes answer (WATCH-2).
type Changes struct {
	Cursor  string   `json:"cursor"`
	Changes []Change `json:"changes"`
}

// Change is one resource's change: its value now, or its deletion (WATCH-2).
type Change struct {
	Type    string          `json:"type"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value,omitempty"`
	Deleted bool            `json:"deleted,omitempty"`
}

// Activity is what a Bot is doing and has lately done (ACT-2).
type Activity struct {
	Current  *CurrentTask   `json:"current,omitempty"`
	Finished []FinishedTask `json:"finished"`
}

// CurrentTask is the task in hand.
type CurrentTask struct {
	Summary   string    `json:"summary"`
	StartedAt time.Time `json:"startedAt"`
}

// FinishedTask is one task that ended.
type FinishedTask struct {
	Summary    string    `json:"summary"`
	FinishedAt time.Time `json:"finishedAt"`
	Outcome    string    `json:"outcome"`
	Links      []Link    `json:"links,omitempty"`
}

// Link is one link a task's agent adapter reported (ACT-4).
type Link struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}
