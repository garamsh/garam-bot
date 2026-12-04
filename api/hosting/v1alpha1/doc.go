// Package v1alpha1 is version v1alpha1 of garam-bot's hosting interface, interface 9: the protocol by
// which a host of Bots, garam-bot run, takes the Bots its place assigns it and reports each one's
// availability and tasks. These are its names, bounds and bodies. README.md beside this file is the normative
// specification, and openapi.yaml its wire form.
package v1alpha1

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// SpecRelease is the release of v1alpha1's specification this package states (VER-1).
const SpecRelease = "0.2.0"

// Version is the version of the protocol these names speak.
const Version = "hosting/v1alpha1"

// PathPrefix is the prefix of every call (T-2).
const PathPrefix = "/" + Version + "/"

// Paths below PathPrefix (T-2).
const (
	// AssignmentPath is the assignment's long poll (ASSIGN-1).
	AssignmentPath = PathPrefix + "assignment"
	// BotsPath is followed by a bot's name and AvailabilitySuffix (REP-1), or by its name, TasksSegment
	// and a task's identifier (TASK-1).
	BotsPath           = PathPrefix + "bots/"
	AvailabilitySuffix = "/availability"
	TasksSegment       = "/tasks/"
)

// The query parameters of the assignment (ASSIGN-2).
const (
	QueryAfter = "after"
	QueryWait  = "wait"
)

// The headers a call reads and answers.
const (
	// HeaderProof carries the client's DPoP proof (PROOF-1).
	HeaderProof = "DPoP"
	// HeaderAuthenticate carries the DPoP challenge of every 401 (PROOF-1).
	HeaderAuthenticate = "WWW-Authenticate"
	// HeaderRetryAfter carries how long to wait, in seconds (REN-1).
	HeaderRetryAfter = "Retry-After"
)

// The bounds the specification sets.
const (
	// MaxWait is the longest a server holds an assignment, and DefaultWait the hold a request that
	// names none asks for (ASSIGN-2).
	MaxWait     = 50 * time.Second
	DefaultWait = MaxWait
	// ReportEvery is the longest a client goes between two reports of one bot (REP-2).
	ReportEvery = 30 * time.Second
	// ReportStale is the age past which the place reads a bot's latest report as Unresponsive (REP-3).
	ReportStale = 60 * time.Second
	// ProofWindow is how far a proof's iat may be from the server's clock (PROOF-1).
	ProofWindow = 60 * time.Second
	// ProofMemory is how long a server remembers a proof's jti (PROOF-1).
	ProofMemory = 2 * ProofWindow
	// MaxCredentialLife bounds a credential's exp - iat (CRED-2).
	MaxCredentialLife = time.Hour
	// MaxMessageBytes is the most a report's message holds (REP-1).
	MaxMessageBytes = 1 << 10
	// MaxSummary is the most characters a task's summary holds (TASK-1).
	MaxSummary = daemon.MaxSummary
	// MaxLinks is the most links a task holds, and MaxLinkURL the most bytes of a link's URL (TASK-1).
	MaxLinks   = daemon.MaxLinks
	MaxLinkURL = daemon.MaxLinkURL
)

// Code names a refusal (T-3).
type Code string

const (
	// CodeInvalid is a body, member, query or path the specification refuses.
	CodeInvalid Code = "invalid"
	// CodeInvalidCredential is a place credential CRED-2 refuses.
	CodeInvalidCredential Code = "invalid_credential"
	// CodeInvalidDPoPProof is a proof PROOF-1 refuses.
	CodeInvalidDPoPProof Code = "invalid_dpop_proof"
	// CodeInvalidKey is a proof signed by another key than the one pinned to the host instance (PIN-1).
	CodeInvalidKey Code = "invalid_key"
	// CodeUnknownHost is a credential naming no host instance the place runs (HOST-1).
	CodeUnknownHost Code = "unknown_host"
	// CodeUnknownBot is a report or a task of a bot the place has not assigned to the host instance (REP-1, TASK-1).
	CodeUnknownBot Code = "unknown_bot"
	// CodeNotFound is a call the protocol does not name.
	CodeNotFound Code = "not_found"
	// CodeTemporarilyUnavailable is a 429 past a limit, or a 503 the server cannot answer now.
	CodeTemporarilyUnavailable Code = "temporarily_unavailable"
)

// Codes is every code of Code, for a reader that checks an answer names one of them.
var Codes = []Code{
	CodeInvalid, CodeInvalidCredential, CodeInvalidDPoPProof, CodeInvalidKey, CodeUnknownHost,
	CodeUnknownBot, CodeNotFound, CodeTemporarilyUnavailable,
}

// ErrorBody is every refusal's body (T-3).
type ErrorBody struct {
	Error       Code   `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// Assignment is the assignment's answer (ASSIGN-1): every Bot the place assigns the host instance.
type Assignment struct {
	// Cursor names this assignment. An answer whose cursor is the one asked after carries the same Bots.
	Cursor string `json:"cursor"`
	// Namespace is the one namespace the host instance's Bots are of.
	Namespace string `json:"namespace"`
	// PC is true where the place is a PC, so the host sets interface 2's model.userLogin (PLACE-1).
	PC bool `json:"pc,omitempty"`
	// Bots is every Bot assigned, empty where none is, in name order.
	Bots []AssignedBot `json:"bots"`
}

// AssignedBot is one Bot of an assignment and what the place gives with it.
type AssignedBot struct {
	// Bot is the Bot in interface 1's file form, as JSON.
	Bot json.RawMessage `json:"bot"`
	// Binding is the controller binding the Bot's owner names, in the schema of interface 12's BIND-1,
	// present only for a Bot a controller declared.
	Binding json.RawMessage `json:"binding,omitempty"`
	// Drain is true while the bot is to take no new message and finish the one in hand (DRAIN-1).
	Drain bool `json:"drain,omitempty"`
}

// Report is one bot's availability, as its part reports it (REP-1).
type Report struct {
	Available bool `json:"available"`
	// Reason is Available where Available is true, and otherwise interface 1's STA-2 reason the part
	// holds.
	Reason string `json:"reason"`
	// Since is when the availability last changed, in RFC 3339.
	Since string `json:"since"`
	// ObservedGeneration is the generation of the Bot the part runs.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Message is display text, at most MaxMessageBytes.
	Message string `json:"message,omitempty"`
}

// ReasonAvailable is the one reason of an available bot (REP-1).
const ReasonAvailable = "Available"

// reasonForm is the form of a condition's reason, as Kubernetes holds it.
var reasonForm = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)

// CheckReport refuses a report REP-1 does not take.
func CheckReport(r Report) error {
	since, err := time.Parse(time.RFC3339, r.Since)
	switch {
	case len(r.Reason) == 0 || len(r.Reason) > 1024 || !reasonForm.MatchString(r.Reason):
		return fmt.Errorf("reason %q is not a condition's reason", r.Reason)
	case r.Available != (r.Reason == ReasonAvailable):
		return errors.New("a report is available exactly where its reason is Available")
	case err != nil:
		return fmt.Errorf("since is not RFC 3339: %w", err)
	case since.IsZero():
		return errors.New("since is zero")
	case r.ObservedGeneration < 0:
		return errors.New("observedGeneration is negative")
	case len(r.Message) > MaxMessageBytes:
		return fmt.Errorf("the message holds more than %d bytes", MaxMessageBytes)
	}
	return nil
}

// Task is one task of a bot as its part reports it (TASK-1): in hand where Outcome is empty, and
// otherwise ended.
type Task struct {
	// Summary is one line of at most MaxSummary characters that names the task (TASK-2).
	Summary string `json:"summary"`
	// Outcome is how the task ended: done, failed or cancelled, an open enumeration.
	Outcome string `json:"outcome,omitempty"`
	// Links are what the bot's agent adapter reported of an ended task.
	Links []daemon.Link `json:"links,omitempty"`
}

var (
	// taskIDForm is a DNS label.
	taskIDForm  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	outcomeForm = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// CheckTask refuses a task, under its identifier, that TASK-1 does not take.
func CheckTask(id string, t Task) error {
	switch {
	case !taskIDForm.MatchString(id):
		return fmt.Errorf("the task's identifier %q is not a DNS label", id)
	case t.Summary == "" || strings.ContainsAny(t.Summary, "\r\n") || utf8.RuneCountInString(t.Summary) > MaxSummary:
		return fmt.Errorf("a summary is one line of 1 to %d characters", MaxSummary)
	case t.Outcome != "" && !outcomeForm.MatchString(t.Outcome):
		return fmt.Errorf("outcome %q is not an outcome", t.Outcome)
	case t.Outcome == "" && len(t.Links) > 0:
		return errors.New("a task in hand has no links")
	case len(t.Links) > MaxLinks:
		return fmt.Errorf("a task holds at most %d links", MaxLinks)
	}
	for _, link := range t.Links {
		u, err := url.Parse(link.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || len(link.URL) > MaxLinkURL {
			return fmt.Errorf("a link is an http or https URL of at most %d bytes", MaxLinkURL)
		}
	}
	return nil
}
