package toolproxy

import (
	"errors"
	"net/url"
)

// Bot is a bot as the place's issuer resolved it, and as a tool token names it.
type Bot struct {
	Namespace, Name, UID string
}

// Mode is how a tool's credential is had (interface 8's DECL-1).
type Mode int

const (
	// ModeGaram is a tool whose token garam issues. This release answers it unsupported.
	ModeGaram Mode = iota
	// ModeSecretRef is a tool whose credential is a bearer token the place holds, read through Secrets.
	ModeSecretRef
	// ModeFederated is a tool whose credential is exchanged at its issuer for the bot's own token.
	ModeFederated
)

// Tool is one tool a bot declares.
type Tool struct {
	Name string
	// Server is the tool's MCP server, an https URL.
	Server *url.URL
	Mode   Mode
	// Federated is the exchange of a ModeFederated tool.
	Federated Federated
}

// Federated is a federated tool's exchange at its issuer (FED-1).
type Federated struct {
	TokenURL *url.URL
	Audience string
	// Scope is the scope asked for, empty for none.
	Scope string
}

var (
	// ErrUnknown is a bot the place does not hold, or a tool it does not declare.
	ErrUnknown = errors.New("the place holds no such bot, or the bot declares no such tool")
	// ErrNoCredential is a secretRef tool whose credential the place does not hold now.
	ErrNoCredential = errors.New("the place holds no credential for the tool")
	// ErrCredential is an issuer's credential refused (ISS-1).
	ErrCredential = errors.New("the issuer's credential is refused")
)
