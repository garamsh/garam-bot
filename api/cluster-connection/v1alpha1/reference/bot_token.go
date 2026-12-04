package reference

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// The bot-token mint, in the form garam answers it (garam's platform/internal/machineapi/bot_token.go,
// at garam 2521883b), except a refused actor token, which is answered as AUTH-5 names it: an RFC 8693 token exchange whose actor is the cluster's token, whose subject is a
// bot's GRN, and whose token is bound by DPoP (RFC 9449) to the key of the proof the request carries.
const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeBot       = "urn:garam:params:oauth:token-type:bot"
	tokenTypeAccess    = "urn:ietf:params:oauth:token-type:access_token"
	proofHeader        = "DPoP"
	nonceHeader        = "DPoP-Nonce"
	dpopType           = "dpop+jwt"
	// proofWindow is how far a proof's iat may be from now, and noncePeriod how long a nonce is issued
	// before the next one; a nonce is taken for one period after that.
	proofWindow    = 60 * time.Second
	noncePeriod    = 5 * time.Minute
	maxProofLength = 4 << 10
)

// issuedToken is RFC 8693's answer.
type issuedToken struct {
	oauthToken
	IssuedTokenType string `json:"issued_token_type"`
}

// nonces are the proof nonce being issued and the one before it. The caller holds s.mu.
type nonces struct {
	current, previous string
	since             time.Time
}

// proof is what a DPoP proof that holds names.
type proof struct {
	thumbprint string
	jti        string
}

// exchangeBotToken answers a token for the bot form names. Every answer carries the current nonce. The
// actor token authenticates the request, and the proof's jti is spent only once it has.
func (s *Server) exchangeBotToken(w http.ResponseWriter, r *http.Request, form url.Values) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nonce, err := s.currentNonce()
	if err != nil {
		s.cfg.Log.Error("bot token exchange failed", "trace_id", traceID(), "error", err)
		writeJSON(w, http.StatusInternalServerError, oauthError{Error: "server_error", Description: internalError})
		return
	}
	w.Header().Set(nonceHeader, nonce)
	refused := func(code, description string) {
		writeJSON(w, http.StatusBadRequest, oauthError{Error: code, Description: description})
	}
	if code, description := botExchangeDefect(form); code != "" {
		refused(code, description)
		return
	}
	checked, claimed, err := s.checkProof(r.Header.Values(proofHeader))
	if err != nil {
		refused("invalid_dpop_proof", err.Error())
		return
	}
	if claimed == "" || (claimed != s.nonces.current && claimed != s.nonces.previous) {
		refused("use_dpop_nonce", "retry with the nonce in DPoP-Nonce")
		return
	}
	if form.Has("audience") && form.Get("audience") != s.tokenURL() {
		refused("invalid_target", "the audience is not this server")
		return
	}
	if strings.TrimSpace(form.Get("scope")) != "" {
		refused("invalid_scope", "no scope is defined for a bot")
		return
	}
	c, ok := s.holderOf(form.Get("actor_token"))
	if !ok {
		w.Header().Set("WWW-Authenticate", `DPoP error="invalid_token"`)
		writeJSON(w, http.StatusUnauthorized,
			oauthError{Error: "invalid_token", Description: "the actor token is not accepted"})
		return
	}
	if !s.places(c.grn, form.Get("subject_token")) {
		refused("invalid_request", "the subject is not a bot placed on this record")
		return
	}
	if s.spent("dpop "+checked.thumbprint+" "+checked.jti, s.cfg.Now().Add(2*proofWindow)) {
		refused("invalid_dpop_proof", "the proof's jti was spent")
		return
	}
	token, err := s.secret()
	if err != nil {
		s.cfg.Log.Error("bot token exchange failed", "trace_id", traceID(), "error", err)
		writeJSON(w, http.StatusInternalServerError, oauthError{Error: "server_error", Description: internalError})
		return
	}
	w.Header().Set(contractHeader, contract)
	writeJSON(w, http.StatusOK, issuedToken{
		oauthToken: oauthToken{
			AccessToken: token, TokenType: "DPoP", ExpiresIn: int64(accessTokenLifetime.Seconds()),
		},
		IssuedTokenType: tokenTypeAccess,
	})
}

// botExchangeDefect is the code and description of the first defect of form, read as the bot-token
// exchange's, or empty.
func botExchangeDefect(form url.Values) (string, string) {
	for _, name := range []string{"client_id", "client_assertion", "client_assertion_type", "client_secret"} {
		if form.Has(name) {
			return "invalid_request", "the bot token exchange takes no " + name
		}
	}
	switch {
	case form.Has("resource"):
		return "invalid_target", "a bot's token names no resource"
	case form.Has("requested_token_type") && form.Get("requested_token_type") != tokenTypeAccess:
		return "invalid_request", "requested_token_type is " + tokenTypeAccess
	case form.Get("subject_token_type") != tokenTypeBot:
		return "invalid_request", "subject_token_type is " + tokenTypeBot
	case form.Get("subject_token") == "":
		return "invalid_request", "subject_token is required"
	case form.Get("actor_token_type") != tokenTypeAccess:
		return "invalid_request", "actor_token_type is " + tokenTypeAccess
	case form.Get("actor_token") == "":
		return "invalid_request", "actor_token is required"
	}
	return "", ""
}

// currentNonce is the nonce being issued, drawn anew once it is noncePeriod old. The caller holds s.mu.
func (s *Server) currentNonce() (string, error) {
	now := s.cfg.Now()
	if s.nonces.current != "" && now.Sub(s.nonces.since) < noncePeriod {
		return s.nonces.current, nil
	}
	next, err := s.secret()
	if err != nil {
		return "", err
	}
	previous := s.nonces.current
	if now.Sub(s.nonces.since) >= 2*noncePeriod {
		previous = ""
	}
	s.nonces = nonces{current: next, previous: previous, since: now}
	return next, nil
}

// checkProof proves values are one DPoP proof for a POST of the token endpoint, and answers what it
// names beside the nonce it claims, which the caller judges.
func (s *Server) checkProof(values []string) (proof, string, error) {
	if len(values) != 1 || len(values[0]) > maxProofLength {
		return proof{}, "", errors.New("the request carries one DPoP proof")
	}
	signed, err := jose.ParseSignedCompact(values[0], []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return proof{}, "", errors.New("the proof is not an ES256 compact JWS")
	}
	header := signed.Signatures[0].Protected
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != dpopType {
		return proof{}, "", errors.New("the proof's typ is not " + dpopType)
	}
	if header.JSONWebKey == nil {
		return proof{}, "", errors.New("the proof carries no jwk")
	}
	key, ok := header.JSONWebKey.Key.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return proof{}, "", errors.New("the proof's jwk is not a P-256 key")
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return proof{}, "", errors.New("the proof's signature does not verify by its jwk")
	}
	var claims struct {
		HTM   string   `json:"htm"`
		HTU   string   `json:"htu"`
		IAT   *float64 `json:"iat"`
		JTI   string   `json:"jti"`
		Nonce string   `json:"nonce"`
		ATH   string   `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return proof{}, "", errors.New("the proof's claims are not a JSON object")
	}
	switch {
	case claims.JTI == "":
		return proof{}, "", errors.New("the proof carries no jti")
	case claims.HTM != http.MethodPost:
		return proof{}, "", errors.New("the proof's htm is not the request's method")
	case claims.HTU != s.tokenURL():
		return proof{}, "", errors.New("the proof's htu is not the request's URL")
	case claims.IAT == nil || s.cfg.Now().Sub(time.Unix(int64(*claims.IAT), 0)).Abs() > proofWindow:
		return proof{}, "", errors.New("the proof's iat is missing or outside the window")
	case claims.ATH != "":
		return proof{}, "", errors.New("the proof's ath names no token the request carries")
	}
	id, err := thumbprint(key)
	if err != nil {
		return proof{}, "", err
	}
	return proof{thumbprint: string(id), jti: claims.JTI}, claims.Nonce, nil
}

// places reports whether subject is the GRN of a bot a live declaration places on the record
// (AUTH-5): grn:<the record's organization>/iam/bot/<declaration id>. The caller holds s.mu.
func (s *Server) places(record GRN, subject string) bool {
	id, ok := strings.CutPrefix(subject, "grn:"+org+"/iam/bot/")
	if !ok {
		return false
	}
	d, ok := s.declarations[id]
	if !ok || d.tombstoned || d.cluster != record {
		return false
	}
	var object declaredObject
	return json.Unmarshal(d.object, &object) == nil && object.Kind == "Bot"
}
