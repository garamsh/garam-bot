// Package v1alpha1 is version v1alpha1 of garam-bot's tool proxy interface, interface 8: the protocol
// by which a workspace's harness calls a bot's MCP servers through its place's tool proxy with a
// short-lived token for each tool, and by which the place's issuer obtains those tokens for a bot. These
// are its names, bounds and bodies. README.md beside this file is the normative specification, and openapi.yaml its wire form.
package v1alpha1

// SpecRelease is the release of v1alpha1's specification this package states (VER-1).
const SpecRelease = "0.2.0"

// Version is the version of the protocol these names speak.
const Version = "tool-proxy/v1alpha1"

// PathPrefix is the prefix of both surfaces' paths (T-2).
const PathPrefix = "/" + Version + "/"

// TokensPath is the issue surface's one call (ISS-2).
const TokensPath = PathPrefix + "tool-tokens"

// ToolsPath is followed by a tool's name on the tool surface (CALL-1).
const ToolsPath = PathPrefix + "tools/"

// Audience is the audience of an issuer's credential at a cluster (ISS-1).
const Audience = "garam-tool-proxy"

// The headers the surfaces read and answer.
const (
	// HeaderAuthorization carries the issuer's credential (ISS-1), the tool token (CALL-2), and the
	// tool's own credential to its server (CALL-3).
	HeaderAuthorization = "Authorization"
	// HeaderAuthenticate carries the Bearer challenge of the tool surface's 401 (CALL-2).
	HeaderAuthenticate = "WWW-Authenticate"
	// HeaderRetryAfter carries how long to wait, in seconds (LIMIT-1, LIMIT-2).
	HeaderRetryAfter = "Retry-After"
)

// Code names a refusal (T-3).
type Code string

const (
	// CodeInvalid is a body, member or method the specification refuses.
	CodeInvalid Code = "invalid"
	// CodeInvalidCredential is an issuer's credential ISS-1 refuses.
	CodeInvalidCredential Code = "invalid_credential"
	// CodeInvalidToken is a tool token CALL-2 refuses.
	CodeInvalidToken Code = "invalid_token"
	// CodeForbidden is a credential naming no issuer the proxy serves (ISS-1), or a tool token presented
	// for another tool or for a tool its bot no longer declares (CALL-2).
	CodeForbidden Code = "forbidden"
	// CodeNotFound is a path that is no call of the surface (ISS-3, CALL-1).
	CodeNotFound Code = "not_found"
	// CodeUnknownTool is a bot the place does not hold, or a tool it does not declare (ISS-2).
	CodeUnknownTool Code = "unknown_tool"
	// CodeUnsupported is a tool whose mode the proxy does not serve (ISS-2).
	CodeUnsupported Code = "unsupported"
	// CodeExchangeFailed is a federated tool's exchange its issuer refused or failed (FED-1).
	CodeExchangeFailed Code = "exchange_failed"
	// CodeBadGateway is a tool's server that answered a redirect, could not be reached, or did not begin
	// its answer in time (CALL-4).
	CodeBadGateway Code = "bad_gateway"
	// CodeTooLarge is a call's body above MaxRequestBody (CALL-5).
	CodeTooLarge Code = "too_large"
	// CodeTemporarilyUnavailable is a 429 past a limit, or a 503 the proxy cannot answer now.
	CodeTemporarilyUnavailable Code = "temporarily_unavailable"
)

// Codes is every code of Code, for a reader that checks an answer names one of them.
var Codes = []Code{
	CodeInvalid, CodeInvalidCredential, CodeInvalidToken, CodeForbidden, CodeNotFound, CodeUnknownTool,
	CodeUnsupported, CodeExchangeFailed, CodeBadGateway, CodeTooLarge, CodeTemporarilyUnavailable,
}
