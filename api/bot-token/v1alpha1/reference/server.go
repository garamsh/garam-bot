package reference

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/time/rate"

	v1alpha1 "github.com/garamsh/garam-bot/api/bot-token/v1alpha1"
)

// The files serve and the fixture subcommands share in the directory.
const (
	// TrustFile holds the serving certificate, PEM, for a client to trust (T-1).
	TrustFile = "ca.pem"
	// URLFile holds the base URL the server is reached at.
	URLFile = "url"
	// CredentialKeyFile holds the key the place's credentials are signed with, readable by this user alone.
	CredentialKeyFile = "credential-key.pem"
	// BotsFile holds the bots the place runs, which the server reads at each request.
	BotsFile = "bots.json"
	// HostsFile holds the host instances of interface 9 the place runs, each with the bots assigned it,
	// which the server reads at each request (BOT-3).
	HostsFile = "hosts.json"
	// BindingsDir holds, for each token answered, the thumbprint of the key it is bound to.
	BindingsDir = "bindings"
	// StartedFile holds when the server started, in Unix seconds, for the fixture to issue a
	// credential before it.
	StartedFile = "started"
)

const (
	// Audience is the audience the place's credentials name for the server.
	Audience = "bot-token-reference"
	// issuer is the iss of the place's credentials.
	issuer = "bot-token-reference"
	// TokenEndpoint is the path, below the base URL, of the token endpoint the reference stands in for
	// garam with. A proof names it as its htu.
	TokenEndpoint = "/oauth/token"
	// lifetime is how long a token answered is accepted for.
	lifetime = time.Hour
	// proofWindow is how far a proof's iat may be from the server's clock.
	proofWindow = time.Minute
	// maxCredentialLife bounds a credential's exp - iat (CRED-2).
	maxCredentialLife = time.Hour
	// limitBurst and limitEvery are each bot's exchanges: at once, and one more after each (LIMIT-1).
	limitBurst = 5
	limitEvery = 30 * time.Second
)

// Owner is who changes a bot at the place: garam, which declared it, or the place itself.
type Owner string

const (
	OwnerGaram   Owner = "garam"
	OwnerCluster Owner = "cluster"
)

// Bots are the bots the place runs, keyed by "<namespace>/<name>".
type Bots map[string]Owner

// Host is a host instance of interface 9: the namespace of its Bots, and those the place assigned it.
type Host struct {
	Namespace string   `json:"namespace"`
	Bots      []string `json:"bots"`
}

// Hosts are the host instances the place runs, by their id.
type Hosts map[string]Host

// hostSubject prefixes the subject of a host instance's credential, before its id.
const hostSubject = "host:"

// server answers interface 6 from memory and from the files of its directory. It stands in for the
// connector and for garam at once: it issues the place's credentials, holds its bots, and mints the
// tokens it answers.
type server struct {
	dir     string
	baseURL string
	keys    jose.JSONWebKeySet
	nonce   string
	// started is when the server started: a credential issued before it is refused, as the spent set
	// does not outlive the process (CRED-3).
	started time.Time

	mu     sync.Mutex
	spent  map[string]bool
	proofs map[string]time.Time
	limits map[string]*rate.Limiter
}

func newServer(dir, baseURL string, credentialKey *ecdsa.PublicKey, started time.Time) *server {
	return &server{
		dir: dir, baseURL: baseURL, nonce: rand.Text(), started: started,
		keys:  jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: credentialKey, KeyID: "reference", Algorithm: string(jose.ES256)}}},
		spent: map[string]bool{}, proofs: map[string]time.Time{}, limits: map[string]*rate.Limiter{},
	}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+v1alpha1.TokenPath, s.token)
	return mux
}

// token is the one call (CRED-2, CRED-3, BOT-1, NONCE-1, EXCH-1, TOK-1).
func (s *server) token(w http.ResponseWriter, r *http.Request) {
	credential, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer {
		credential = ""
	}
	subject, err := s.verify(credential)
	if err != nil {
		refuse(w, http.StatusUnauthorized, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidCredential})
		return
	}
	bot, err := s.botOf(subject, r.Header.Values(v1alpha1.HeaderBot))
	var unknown unknownBot
	switch {
	case errors.As(err, &unknown):
		refuse(w, http.StatusForbidden, v1alpha1.ErrorBody{Error: v1alpha1.CodeUnknownBot, Description: string(unknown)})
		return
	case err != nil:
		refuse(w, http.StatusServiceUnavailable, v1alpha1.ErrorBody{Error: v1alpha1.CodeTemporarilyUnavailable})
		return
	}
	// A credential is spent for the bot it obtained a token for: a host's serves each of its bots once
	// (CRED-3, BOT-3).
	digest := sha256.Sum256([]byte(credential))
	spentKey := hex.EncodeToString(digest[:]) + "/" + bot
	w.Header().Set(v1alpha1.HeaderNonce, s.nonce)
	proofs := r.Header.Values(v1alpha1.HeaderProof)
	if len(proofs) == 0 {
		s.askNonce(w)
		return
	}
	key, err := s.proofKey(proofs)
	var nonce nonceError
	switch {
	case errors.As(err, &nonce):
		s.askNonce(w)
		return
	case err != nil:
		refuse(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidDPoPProof})
		return
	}
	s.mu.Lock()
	if s.spent[spentKey] {
		s.mu.Unlock()
		refuse(w, http.StatusUnauthorized, v1alpha1.ErrorBody{Error: v1alpha1.CodeInvalidCredential})
		return
	}
	limit, ok := s.limits[bot]
	if !ok {
		limit = rate.NewLimiter(rate.Every(limitEvery), limitBurst)
		s.limits[bot] = limit
	}
	if !limit.Allow() {
		s.mu.Unlock()
		w.Header().Set("Retry-After", strconv.Itoa(int(limitEvery/time.Second)))
		refuse(w, http.StatusTooManyRequests, v1alpha1.ErrorBody{Error: v1alpha1.CodeTemporarilyUnavailable})
		return
	}
	s.spent[spentKey] = true
	s.mu.Unlock()
	token := "reference_bt_" + rand.Text()
	if err := s.bind(token, key); err != nil {
		refuse(w, http.StatusServiceUnavailable, v1alpha1.ErrorBody{Error: v1alpha1.CodeTemporarilyUnavailable})
		return
	}
	writeJSON(w, http.StatusOK, v1alpha1.Token{
		AccessToken: token, TokenType: v1alpha1.TokenTypeDPoP, ExpiresIn: int64(lifetime / time.Second),
	})
}

// unknownBot is why a request names no bot the place runs under a garam identity (BOT-1, BOT-3).
type unknownBot string

func (u unknownBot) Error() string { return string(u) }

// botOf resolves the bot, "<namespace>/<name>", a request is for, from the credential's subject, what
// the place runs and the Garam-Bot header named: a single bot's credential names its bot, and the
// header, where given, names it; a host's request names one bot the place assigned it (BOT-1, BOT-3).
func (s *server) botOf(subject string, named []string) (string, error) {
	if len(named) > 1 {
		return "", unknownBot("Garam-Bot is given more than once")
	}
	header := strings.Join(named, "")
	bot := subject
	if id, ok := strings.CutPrefix(subject, hostSubject); ok {
		hosts, err := readHosts(s.dir)
		if err != nil {
			return "", err
		}
		h, ok := hosts[id]
		if !ok || !slices.Contains(h.Bots, header) {
			return "", unknownBot("a host's request names in Garam-Bot no bot the place assigned it")
		}
		bot = h.Namespace + "/" + header
	} else if _, name, _ := strings.Cut(subject, "/"); len(named) == 1 && header != name {
		return "", unknownBot("Garam-Bot names another bot than the credential's")
	}
	bots, err := readBots(s.dir)
	if err != nil {
		return "", err
	}
	if bots[bot] != OwnerGaram {
		return "", unknownBot("the place runs no such bot under a garam identity")
	}
	return bot, nil
}

func (s *server) askNonce(w http.ResponseWriter) {
	refuse(w, http.StatusBadRequest, v1alpha1.ErrorBody{Error: v1alpha1.CodeUseDPoPNonce, HTU: s.baseURL + TokenEndpoint})
}

// verify answers the bot a credential names, "<namespace>/<name>", or the host, "host:<id>", where it is one the server signed
// for its audience since it started, lives an hour at most, and has not expired.
func (s *server) verify(credential string) (string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	var claims jwt.Claims
	if err := token.Claims(s.keys, &claims); err != nil {
		return "", err
	}
	if err := claims.Validate(jwt.Expected{Issuer: issuer, AnyAudience: jwt.Audience{Audience}, Time: time.Now()}); err != nil {
		return "", err
	}
	switch {
	case len(claims.Audience) != 1:
		return "", errors.New("the credential names more than one audience")
	case claims.Expiry == nil || claims.IssuedAt == nil || !strings.Contains(claims.Subject, "/") && !strings.HasPrefix(claims.Subject, hostSubject):
		return "", errors.New("the credential names no bot, or no exp or iat")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > maxCredentialLife:
		return "", errors.New("the credential lives longer than an hour")
	case claims.IssuedAt.Time().Before(s.started):
		return "", errors.New("the credential was issued before the server started")
	}
	return claims.Subject, nil
}

// nonceError is a proof that carries no nonce, or another than the server's.
type nonceError struct{}

func (nonceError) Error() string { return "the proof carries no current nonce" }

// proofKey verifies the one proof as garam's token endpoint does, and answers its key's thumbprint.
func (s *server) proofKey(proofs []string) (string, error) {
	if len(proofs) != 1 || len(proofs[0]) > 4096 {
		return "", errors.New("not one proof")
	}
	signed, err := jose.ParseSignedCompact(proofs[0], []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 {
		return "", errors.New("not one ES256 signature")
	}
	header := signed.Signatures[0].Header
	if header.JSONWebKey == nil || !header.JSONWebKey.IsPublic() || header.ExtraHeaders[jose.HeaderType] != "dpop+jwt" {
		return "", errors.New("no public jwk, or not a dpop+jwt")
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		return "", err
	}
	var claims struct {
		HTM   string `json:"htm"`
		HTU   string `json:"htu"`
		IAT   int64  `json:"iat"`
		JTI   string `json:"jti"`
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", err
	}
	iat := time.Unix(claims.IAT, 0)
	if claims.HTM != http.MethodPost || claims.HTU != s.baseURL+TokenEndpoint || claims.JTI == "" ||
		time.Since(iat).Abs() > proofWindow {
		return "", errors.New("the proof names another method or URL, or is outside its minute")
	}
	if claims.Nonce != s.nonce {
		return "", nonceError{}
	}
	sum, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.proofs[claims.JTI]; seen {
		return "", errors.New("the proof was spent")
	}
	s.proofs[claims.JTI] = iat
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

// bind records the thumbprint of the key token is bound to, for the fixture's binding subcommand.
func (s *server) bind(token, thumbprint string) error {
	dir := filepath.Join(s.dir, BindingsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, bindingName(token)), []byte(thumbprint), 0o600)
}

func bindingName(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func readBots(dir string) (Bots, error) {
	read, err := os.ReadFile(filepath.Join(dir, BotsFile))
	if errors.Is(err, os.ErrNotExist) {
		return Bots{}, nil
	}
	if err != nil {
		return nil, err
	}
	bots := Bots{}
	if err := json.Unmarshal(read, &bots); err != nil {
		return nil, fmt.Errorf("%s: %w", BotsFile, err)
	}
	return bots, nil
}

func readHosts(dir string) (Hosts, error) {
	read, err := os.ReadFile(filepath.Join(dir, HostsFile))
	if errors.Is(err, os.ErrNotExist) {
		return Hosts{}, nil
	}
	if err != nil {
		return nil, err
	}
	hosts := Hosts{}
	if err := json.Unmarshal(read, &hosts); err != nil {
		return nil, fmt.Errorf("%s: %w", HostsFile, err)
	}
	return hosts, nil
}

func refuse(w http.ResponseWriter, status int, body v1alpha1.ErrorBody) {
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
