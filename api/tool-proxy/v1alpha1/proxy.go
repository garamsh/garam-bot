package v1alpha1

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// The bounds the specification sets.
const (
	// MaxTokenLife bounds a tool token's life (TOKEN-1), and an issuer's credential's (ISS-1).
	MaxTokenLife = time.Hour
	// MaxIdentity bounds each identity member of a TokenRequest (ISS-2).
	MaxIdentity = 253
	// MaxSubjectBytes bounds a TokenRequest's subject (ISS-2), as interface 7 bounds it.
	MaxSubjectBytes = 16 << 10
	// MaxRequestBody bounds a tool call's body (CALL-5).
	MaxRequestBody = 4 << 20
	// UpstreamHeaderTimeout bounds how long a tool's server or issuer may take to begin its answer
	// (CALL-4, FED-1).
	UpstreamHeaderTimeout = 2 * time.Minute
	// CredentialLeeway bounds the clock skew an issuer's credential's iat and nbf are read with. Its exp
	// is read with none (ISS-1).
	CredentialLeeway = 60 * time.Second
)

// ForwardedHeaders are the only headers of a tool call the proxy forwards to the tool's server
// (CALL-3): MCP's Streamable HTTP transport's own.
var ForwardedHeaders = []string{"Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-Id"}

// TransportHeaders are the headers an HTTP transport sets on a forwarded call, which the tool's server
// may receive beside ForwardedHeaders and the tool's credential (CALL-3).
var TransportHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Accept-Encoding", "User-Agent"}

// CallMethods are the methods of MCP's Streamable HTTP transport, the only ones the tool surface takes
// (CALL-1).
var CallMethods = []string{"POST", "GET", "DELETE"}

// The RFC 8693 names of a federated tool's exchange (FED-1).
const (
	GrantTypeTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	TokenTypeJWT           = "urn:ietf:params:oauth:token-type:jwt"
	TokenTypeAccessToken   = "urn:ietf:params:oauth:token-type:access_token"
)

// TokenRequest is the body of a tool tokens call: the bot as the issuer resolved it, the tool, and, for
// a federated tool, the bot's own token for the tool's audience (ISS-2).
type TokenRequest struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	Tool      string `json:"tool"`
	// Subject is the bot's own token issued for the federated tool's audience, which the proxy exchanges
	// at the tool's issuer (FED-1). It is given for a federated tool alone.
	Subject string `json:"subject,omitempty"`
}

// Check reports whether r names a bot and a tool, each identity member given and within MaxIdentity,
// and a subject within MaxSubjectBytes (ISS-2).
func (r TokenRequest) Check() error {
	for _, m := range []struct{ member, value string }{
		{"namespace", r.Namespace}, {"name", r.Name}, {"uid", r.UID}, {"tool", r.Tool},
	} {
		if m.value == "" || len(m.value) > MaxIdentity {
			return fmt.Errorf("%s is required, and at most %d bytes", m.member, MaxIdentity)
		}
	}
	if len(r.Subject) > MaxSubjectBytes {
		return fmt.Errorf("the subject is above %d bytes", MaxSubjectBytes)
	}
	return nil
}

// ToolToken is the answer of a tool tokens call (ISS-2, TOKEN-1).
type ToolToken struct {
	Token string `json:"token"`
	// ExpiresIn is the seconds the token lives, at most MaxTokenLife's.
	ExpiresIn int64 `json:"expiresIn"`
}

// ErrorBody is every refusal of both surfaces (T-3).
type ErrorBody struct {
	Error       Code   `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// ExchangeAnswer is the members of an RFC 8693 answer the proxy reads (FED-1).
type ExchangeAnswer struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

// ParseTokenRequest reads body as T-3 has it: exactly one object, whose members are TokenRequest's,
// each once and named case-sensitively, each a string, and nothing after it. It does not Check the
// request.
func ParseTokenRequest(body []byte) (TokenRequest, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return TokenRequest{}, errors.New("the body is no JSON object")
	}
	var request TokenRequest
	members := map[string]*string{
		"namespace": &request.Namespace, "name": &request.Name, "uid": &request.UID,
		"tool": &request.Tool, "subject": &request.Subject,
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return TokenRequest{}, errors.New("the body is no JSON object")
		}
		into, known := members[name]
		switch {
		case !known:
			return TokenRequest{}, fmt.Errorf("the member %q is not TokenRequest's", name)
		case seen[name]:
			return TokenRequest{}, fmt.Errorf("the member %q is named twice", name)
		}
		seen[name] = true
		if err := decoder.Decode(into); err != nil {
			return TokenRequest{}, fmt.Errorf("the member %q is no string", name)
		}
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return TokenRequest{}, errors.New("the body is no JSON object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return TokenRequest{}, errors.New("the body carries something after its object")
	}
	return request, nil
}

// toolName is interface 1's pattern of a tool's name.
var toolName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// MaxToolName bounds a tool's name, as interface 1 bounds it (CALL-1).
const MaxToolName = 63

// IsToolName reports whether name is a tool's name as interface 1 admits it, the one form of a tool's
// path segment the tool surface takes (CALL-1).
func IsToolName(name string) bool {
	return len(name) <= MaxToolName && toolName.MatchString(name)
}

// CheckToolURL refuses a tool's server or token URL that DECL-2 holds unavailable: one that is not
// an https URL, whose host is an IP literal, or whose host's last label does not begin with a letter.
func CheckToolURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("the URL does not parse")
	}
	host := u.Hostname()
	last := host[strings.LastIndex(host, ".")+1:]
	switch {
	case u.Scheme != "https" || u.Host == "":
		return errors.New("the URL is not https")
	case net.ParseIP(host) != nil:
		return errors.New("the URL's host is an IP literal")
	case last == "" || !isLetter(last[0]):
		return errors.New("the URL's host does not end in a label beginning with a letter")
	}
	return nil
}

// isLetter reports whether c is an ASCII letter.
func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// RefusedPrefixes are the fixed ranges SEC-4 refuses a connection to: loopback, unspecified,
// link-local, private, multicast and broadcast addresses.
var RefusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// CheckDialAddress refuses an address SEC-4 refuses a connection to: one of RefusedPrefixes or of own,
// the place's own ranges, unless allowed holds it. An IPv4 address mapped into IPv6 is read as the
// IPv4 address it maps, and a zone is ignored.
func CheckDialAddress(address netip.Addr, own, allowed []netip.Prefix) error {
	address = address.WithZone("").Unmap()
	if !address.IsValid() {
		return errors.New("the address is not an IP address")
	}
	for _, prefix := range allowed {
		if prefix.Contains(address) {
			return nil
		}
	}
	for _, refused := range [][]netip.Prefix{RefusedPrefixes, own} {
		for _, prefix := range refused {
			if prefix.Contains(address) {
				return errors.New("the address is one of the place's own network")
			}
		}
	}
	return nil
}

// DialControl is a net.Dialer's Control that refuses each connection CheckDialAddress refuses. It
// is called with the address the dialer is about to connect to, after the name is resolved, so it
// holds against a name resolved again to another address (SEC-4).
func DialControl(own, allowed []netip.Prefix) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		addrPort, err := netip.ParseAddrPort(address)
		if err != nil {
			return errors.New("the dialed address is not an IP address and port")
		}
		return CheckDialAddress(addrPort.Addr(), own, allowed)
	}
}

// BearerToken is the token of an Authorization header's value, whose scheme is Bearer in any case
// (T-4), or "" where it carries none.
func BearerToken(authorization string) string {
	scheme, token, found := strings.Cut(authorization, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimLeft(token, " ")
}
