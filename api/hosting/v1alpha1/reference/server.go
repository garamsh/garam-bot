package reference

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

const (
	// Audience is the audience the place's credentials name for the server.
	Audience = "hosting-reference"
	// issuer is the iss of the place's credentials.
	issuer = "hosting-reference"
	// maxReportBytes bounds a report's body: a message of MaxMessageBytes and the members around it.
	maxReportBytes = 4 << 10
	// maxTaskBytes bounds a task's body: MaxLinks links of MaxLinkURL, their titles and the summary.
	maxTaskBytes = 64 << 10
)

// server answers interface 9 from its place.
type server struct {
	place   *place
	origin  *url.URL
	keys    jose.JSONWebKeySet
	started time.Time
}

func newServer(p *place, baseURL string, credentialKey *ecdsa.PublicKey, started time.Time) (*server, error) {
	origin, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	return &server{
		place: p, origin: origin, started: started,
		keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: credentialKey, KeyID: "reference", Algorithm: string(jose.ES256)}}},
	}, nil
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+v1alpha1.AssignmentPath, s.authenticated(s.assignment))
	mux.HandleFunc("PUT "+v1alpha1.BotsPath+"{name}"+v1alpha1.AvailabilitySuffix, s.authenticated(s.report))
	mux.HandleFunc("PUT "+v1alpha1.BotsPath+"{name}"+v1alpha1.TasksSegment+"{task}", s.authenticated(s.task))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, http.StatusNotFound, v1alpha1.CodeNotFound, "no such call")
	})
	return recovering(mux)
}

// recovering answers a handler's panic with 503 temporarily_unavailable where nothing is answered yet
// (T-3). net/http would close the connection instead.
func recovering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &answering{ResponseWriter: w}
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler || rw.answered { //nolint:errorlint // ErrAbortHandler is compared, as net/http does
				panic(recovered)
			}
			refuse(rw, http.StatusServiceUnavailable, v1alpha1.CodeTemporarilyUnavailable, "the server failed")
		}()
		next.ServeHTTP(rw, r)
	})
}

// answering records whether a response has begun.
type answering struct {
	http.ResponseWriter
	answered bool
}

func (a *answering) WriteHeader(status int) {
	a.answered = true
	a.ResponseWriter.WriteHeader(status)
}

func (a *answering) Write(b []byte) (int, error) {
	a.answered = true
	return a.ResponseWriter.Write(b)
}

// authenticated runs next for a request whose credential, proof and key hold, from a host instance
// (CRED-2, LIMIT-1, HOST-1, PROOF-1, PIN-1).
func (s *server) authenticated(next func(http.ResponseWriter, *http.Request, *instance)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		credential, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer {
			credential = ""
		}
		id, err := s.verify(credential)
		if err != nil {
			challenge(w, v1alpha1.CodeInvalidCredential, "the place's credential does not hold")
			return
		}
		p := s.place
		p.mu.Lock()
		if !p.limiter(id).Allow() {
			p.mu.Unlock()
			retry(w, instanceEvery)
			refuse(w, http.StatusTooManyRequests, v1alpha1.CodeTemporarilyUnavailable, "the instance's request limit")
			return
		}
		inst, ok := p.instances[id]
		if !ok || !inst.running {
			p.mu.Unlock()
			challenge(w, v1alpha1.CodeInvalidCredential, "the credential's instance does not run")
			return
		}
		host, instanceKey := inst.namespace != "", inst.key()
		p.mu.Unlock()
		if !host {
			refuse(w, http.StatusForbidden, v1alpha1.CodeUnknownHost, "the instance is no host of Bots")
			return
		}
		thumbprint, err := s.proofKey(r, credential)
		if err != nil {
			challenge(w, v1alpha1.CodeInvalidDPoPProof, err.Error())
			return
		}
		p.mu.Lock()
		pinned, held := p.pins[instanceKey]
		if !held {
			p.pins[instanceKey] = thumbprint
		}
		p.mu.Unlock()
		if held && pinned != thumbprint {
			challenge(w, v1alpha1.CodeInvalidKey, "another key is pinned to the instance")
			return
		}
		next(w, r, inst)
	}
}

// verify answers the instance a credential names, where it is one the server signed for its audience
// since it started, lives an hour at most, and has not expired.
func (s *server) verify(credential string) (string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	var claims jwt.Claims
	if err := token.Claims(s.keys, &claims); err != nil {
		return "", err
	}
	// No leeway: CRED-2 takes no credential past its exp.
	if err := claims.ValidateWithLeeway(jwt.Expected{Issuer: issuer, AnyAudience: jwt.Audience{Audience}, Time: time.Now()}, 0); err != nil {
		return "", err
	}
	switch {
	case len(claims.Audience) != 1:
		return "", errors.New("the credential names more than one audience")
	case claims.Expiry == nil || claims.IssuedAt == nil || claims.Subject == "":
		return "", errors.New("the credential names no instance, or no exp or iat")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > v1alpha1.MaxCredentialLife:
		return "", errors.New("the credential lives longer than an hour")
	case claims.IssuedAt.Time().Before(s.started):
		return "", errors.New("the credential was issued before the server started")
	}
	return claims.Subject, nil
}

// proofKey verifies the request's one proof for its method, URL and credential, and answers its key's
// thumbprint (PROOF-1).
func (s *server) proofKey(r *http.Request, credential string) (string, error) {
	proofs := r.Header.Values(v1alpha1.HeaderProof)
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
		return "", errors.New("the proof does not verify")
	}
	var claims struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		IAT int64  `json:"iat"`
		JTI string `json:"jti"`
		ATH string `json:"ath"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errors.New("the proof's claims are not JSON")
	}
	htu, err := url.Parse(claims.HTU)
	if err != nil || htu.Scheme != s.origin.Scheme || htu.Host != s.origin.Host || htu.Path != r.URL.Path || htu.RawQuery != "" {
		return "", errors.New("the proof names another URL")
	}
	digest := sha256.Sum256([]byte(credential))
	iat := time.Unix(claims.IAT, 0)
	p := s.place
	p.mu.Lock()
	now := p.clock()
	p.mu.Unlock()
	switch {
	case claims.HTM != r.Method:
		return "", errors.New("the proof names another method")
	case claims.ATH != base64.RawURLEncoding.EncodeToString(digest[:]):
		return "", errors.New("the proof names another credential")
	case claims.JTI == "" || now.Sub(iat).Abs() > v1alpha1.ProofWindow:
		return "", errors.New("the proof has no jti, or is outside its window")
	}
	sum, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now = p.clock()
	for jti, seen := range p.proofs {
		if now.Sub(seen) > v1alpha1.ProofMemory {
			delete(p.proofs, jti)
		}
	}
	if _, seen := p.proofs[claims.JTI]; seen {
		return "", errors.New("the proof's jti was seen")
	}
	p.proofs[claims.JTI] = now
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

// assignment answers the instance's assignment at once where the cursor asked after is not its
// current one, and otherwise holds the request up to its wait, answering on a change (ASSIGN-1,
// ASSIGN-2).
func (s *server) assignment(w http.ResponseWriter, r *http.Request, inst *instance) {
	if !noBody(w, r) {
		return
	}
	query := r.URL.Query()
	wait := v1alpha1.DefaultWait
	for name, values := range query {
		switch {
		case len(values) != 1:
			refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "a query parameter is given more than once")
			return
		case name == v1alpha1.QueryAfter:
		case name == v1alpha1.QueryWait:
			seconds, err := strconv.Atoi(values[0])
			if err != nil || seconds < 0 || time.Duration(seconds)*time.Second > v1alpha1.MaxWait {
				refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "wait is not a whole number of seconds from 0 to 50")
				return
			}
			wait = time.Duration(seconds) * time.Second
		default:
			refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "no such query parameter: "+name)
			return
		}
	}
	after, asked := query[v1alpha1.QueryAfter]
	p := s.place
	p.mu.Lock()
	if asked && after[0] == inst.cursor() {
		changed := inst.changed
		p.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-changed:
		case <-timer.C:
		case <-r.Context().Done():
		}
		timer.Stop()
		p.mu.Lock()
	}
	answer := inst.assignment()
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, answer)
}

// report takes one bot's report (REP-1).
func (s *server) report(w http.ResponseWriter, r *http.Request, inst *instance) {
	name := r.PathValue("name")
	p := s.place
	p.mu.Lock()
	_, assigned := inst.bots[name]
	p.mu.Unlock()
	if !assigned {
		refuse(w, http.StatusForbidden, v1alpha1.CodeUnknownBot, "the place assigned the instance no such bot")
		return
	}
	var body v1alpha1.Report
	err := decodeWhole(http.MaxBytesReader(w, r.Body, maxReportBytes), &body)
	if err == nil {
		err = v1alpha1.CheckReport(body)
	}
	if err != nil {
		refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "the body is not a report: "+err.Error())
		return
	}
	p.mu.Lock()
	// The bot may have been unassigned while the body was read.
	if _, assigned := inst.bots[name]; assigned {
		inst.reports[name] = report{body: body, taken: p.clock()}
	}
	p.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// task takes one report of a bot's task (TASK-1, TASK-4), completing a pending stop where it ends
// the task in hand (DRAIN-2).
func (s *server) task(w http.ResponseWriter, r *http.Request, inst *instance) {
	name, id := r.PathValue("name"), r.PathValue("task")
	p := s.place
	p.mu.Lock()
	_, assigned := inst.bots[name]
	p.mu.Unlock()
	if !assigned {
		refuse(w, http.StatusForbidden, v1alpha1.CodeUnknownBot, "the place assigned the instance no such bot")
		return
	}
	var body v1alpha1.Task
	err := decodeWhole(http.MaxBytesReader(w, r.Body, maxTaskBytes), &body)
	if err == nil {
		err = v1alpha1.CheckTask(id, body)
	}
	if err != nil {
		refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "the body is not a task: "+err.Error())
		return
	}
	p.mu.Lock()
	// The bot may have been unassigned while the body was read.
	if _, assigned := inst.bots[name]; assigned {
		inst.take(name, id, body, p.clock())
	}
	p.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// noBody refuses a request whose body is not empty or {} with 400 invalid, so a member the server does
// not know is never taken in silence (T-2).
func noBody(w http.ResponseWriter, r *http.Request) bool {
	read, err := io.ReadAll(io.LimitReader(r.Body, 4<<10))
	if err == nil && len(bytes.TrimSpace(read)) > 0 {
		err = decodeWhole(bytes.NewReader(read), &struct{}{})
	}
	if err != nil {
		refuse(w, http.StatusBadRequest, v1alpha1.CodeInvalid, "the call takes no body")
		return false
	}
	return true
}

// decodeWhole decodes one JSON value into into, refusing a member it does not name and anything after
// the value (T-2).
func decodeWhole(r io.Reader, into any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("data after the body")
	}
	return nil
}

// challenge refuses with 401 and the DPoP challenge (PROOF-1).
func challenge(w http.ResponseWriter, code v1alpha1.Code, description string) {
	w.Header().Set(v1alpha1.HeaderAuthenticate, fmt.Sprintf(`DPoP error=%q, algs="ES256"`, code))
	refuse(w, http.StatusUnauthorized, code, description)
}

func retry(w http.ResponseWriter, after time.Duration) {
	w.Header().Set(v1alpha1.HeaderRetryAfter, strconv.Itoa(max(1, int(after/time.Second))))
}

func refuse(w http.ResponseWriter, status int, code v1alpha1.Code, description string) {
	writeJSON(w, status, v1alpha1.ErrorBody{Error: code, Description: description})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
