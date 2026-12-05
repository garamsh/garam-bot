package daemon

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/time/rate"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// HostingAudience is the audience a place credential names for interface 9's server.
const HostingAudience = "garam-hosting"

// The limit of each host instance (LIMIT-1): its burst, and the time it takes to give back one call.
// It leaves room for the 30-second reports of some 60 Bots.
const (
	HostingBurst = 60
	HostingEvery = 500 * time.Millisecond
)

const (
	// maxReportBytes bounds a report's body: a message of 1 KiB and the members around it.
	maxReportBytes = 4 << 10
	// maxTaskBytes bounds a task's body: its links, their titles and the summary.
	maxTaskBytes = 64 << 10
	// maxProofBytes bounds a DPoP proof.
	maxProofBytes = 4 << 10
)

// ErrNotAHost is a workload instance that runs and hosts no Bot (HOST-1).
var ErrNotAHost = errors.New("no host of Bots")

// HostingPlaces is what interface 9's server asks of the places it serves.
type HostingPlaces interface {
	// Trust is the issuer of the place's credentials and the keys they verify with (CRED-1, CRED-4).
	Trust() (issuer string, keys jose.JSONWebKeySet)
	// Resolve answers the running host instance a credential's subject names. It refuses one that does
	// not run with ErrNoHost, and one that is no host with ErrNotAHost.
	Resolve(subject string) (HostingSession, error)
}

// HostingSession is one running host instance.
type HostingSession struct {
	// Pin names the process whose key is pinned (PIN-1).
	Pin string
	// Instance is the host child's instance as Place knows it.
	Instance string
	Place    Service
}

// HostChild is the places of one daemon: its own, whose one host is the host child (CRED-4).
func HostChild(svc Service) HostingPlaces { return hostChild{svc} }

type hostChild struct{ svc Service }

func (h hostChild) Trust() (string, jose.JSONWebKeySet) {
	return v1alpha1.IssuerPrefix + h.svc.Place().ID, h.svc.JWKS()
}

func (h hostChild) Resolve(subject string) (HostingSession, error) {
	host := h.svc.Place().Host
	if host.State != v1alpha1.HostRunning || host.Instance != subject {
		return HostingSession{}, ErrNoHost
	}
	return HostingSession{Pin: subject, Instance: subject, Place: h.svc}, nil
}

// HostingOptions configure interface 9's server.
type HostingOptions struct {
	Places HostingPlaces
	// Origin is the URL the server is reached at, which a proof's htu names (PROOF-1).
	Origin string
	// Logger receives each call; slog.Default() where nil.
	Logger *slog.Logger
	// Now is the clock; time.Now where nil.
	Now func() time.Time
}

// hostingServer answers interface 9.
type hostingServer struct {
	places  HostingPlaces
	origin  *url.URL
	log     *slog.Logger
	now     func() time.Time
	started time.Time

	mu     sync.Mutex
	pins   map[string]string
	proofs map[string]time.Time
	limits map[string]*rate.Limiter
}

// NewHostingHandler serves interface 9. A credential issued before this call is refused (CRED-2).
func NewHostingHandler(opts HostingOptions) (http.Handler, error) {
	origin, err := url.Parse(opts.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" {
		return nil, fmt.Errorf("the hosting origin %q is not an https URL", opts.Origin)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &hostingServer{
		places: opts.Places, origin: origin, log: opts.Logger, now: opts.Now,
		// A credential's iat is in whole seconds.
		started: opts.Now().Truncate(time.Second),
		pins:    map[string]string{}, proofs: map[string]time.Time{}, limits: map[string]*rate.Limiter{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+hosting.AssignmentPath, s.authenticated(s.assignment))
	mux.HandleFunc("PUT "+hosting.BotsPath+"{name}"+hosting.AvailabilitySuffix, s.authenticated(s.report))
	mux.HandleFunc("PUT "+hosting.BotsPath+"{name}"+hosting.TasksSegment+"{task}", s.authenticated(s.task))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuseHost(w, http.StatusNotFound, hosting.CodeNotFound, "no such call")
	})
	return s.recovering(mux), nil
}

// recovering answers a handler's panic with 503 temporarily_unavailable where nothing is answered yet
// (T-3).
func (s *hostingServer) recovering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w}
		defer func() {
			v := recover()
			switch {
			case v == nil:
			case v == http.ErrAbortHandler:
				panic(v)
			case rec.status != 0:
				s.log.Error("the hosting server failed while it answered", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				panic(http.ErrAbortHandler)
			default:
				s.log.Error("the hosting server failed", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				refuseHost(rec, http.StatusServiceUnavailable, hosting.CodeTemporarilyUnavailable, "the server failed")
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// authenticated runs next for a request whose credential, proof and key hold, from a host instance
// (CRED-2, LIMIT-1, HOST-1, PROOF-1, PIN-1).
func (s *hostingServer) authenticated(next func(http.ResponseWriter, *http.Request, HostingSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := &recorder{ResponseWriter: w}
		var instance string
		// SEC-1: the instance, the call and its outcome, and nothing more.
		defer func() {
			s.log.Debug("hosting request", "instance", instance, "route", r.Pattern, "status", rec.status)
		}()
		w = rec
		credential, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer {
			credential = ""
		}
		subject, err := s.verify(credential)
		if err != nil {
			challenge(w, hosting.CodeInvalidCredential, "the place's credential does not hold")
			return
		}
		if !s.limiter(subject).AllowN(s.now(), 1) {
			w.Header().Set(hosting.HeaderRetryAfter, "1")
			refuseHost(w, http.StatusTooManyRequests, hosting.CodeTemporarilyUnavailable, "the instance's request limit")
			return
		}
		instance = subject
		session, err := s.places.Resolve(subject)
		switch {
		case errors.Is(err, ErrNotAHost):
			refuseHost(w, http.StatusForbidden, hosting.CodeUnknownHost, "the instance is no host of Bots")
			return
		case err != nil:
			challenge(w, hosting.CodeInvalidCredential, "the credential's instance does not run")
			return
		}
		thumbprint, err := s.proofKey(r, credential)
		if err != nil {
			challenge(w, hosting.CodeInvalidDPoPProof, err.Error())
			return
		}
		s.mu.Lock()
		pinned, held := s.pins[session.Pin]
		if !held {
			s.pins[session.Pin] = thumbprint
		}
		s.mu.Unlock()
		if held && pinned != thumbprint {
			challenge(w, hosting.CodeInvalidKey, "another key is pinned to the instance")
			return
		}
		next(w, r, session)
	}
}

// verify answers the instance a credential names, where it is one the place signed for this server
// since it started, lives an hour at most, and has not expired (CRED-2).
func (s *hostingServer) verify(credential string) (string, error) {
	token, err := jwt.ParseSigned(credential, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	issuer, keys := s.places.Trust()
	var claims jwt.Claims
	if err := token.Claims(keys, &claims); err != nil {
		return "", err
	}
	// No leeway: CRED-2 takes no credential past its exp.
	expected := jwt.Expected{Issuer: issuer, AnyAudience: jwt.Audience{HostingAudience}, Time: s.now()}
	if err := claims.ValidateWithLeeway(expected, 0); err != nil {
		return "", err
	}
	switch {
	case len(claims.Audience) != 1:
		return "", errors.New("the credential names more than one audience")
	case claims.Expiry == nil || claims.IssuedAt == nil || claims.Subject == "":
		return "", errors.New("the credential names no instance, or no exp or iat")
	case claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > hosting.MaxCredentialLife:
		return "", errors.New("the credential lives longer than an hour")
	case claims.IssuedAt.Time().Before(s.started):
		return "", errors.New("the credential was issued before the server started")
	}
	return claims.Subject, nil
}

// proofKey verifies the request's one proof for its method, URL and credential, and answers its key's
// thumbprint (PROOF-1).
func (s *hostingServer) proofKey(r *http.Request, credential string) (string, error) {
	proofs := r.Header.Values(hosting.HeaderProof)
	if len(proofs) != 1 || len(proofs[0]) > maxProofBytes {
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
	if _, ok := header.JSONWebKey.Key.(*ecdsa.PublicKey); !ok {
		return "", errors.New("the jwk is not an EC key")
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
	now := s.now()
	switch {
	case claims.HTM != r.Method:
		return "", errors.New("the proof names another method")
	case claims.ATH != base64.RawURLEncoding.EncodeToString(digest[:]):
		return "", errors.New("the proof names another credential")
	case claims.JTI == "" || now.Sub(time.Unix(claims.IAT, 0)).Abs() > hosting.ProofWindow:
		return "", errors.New("the proof has no jti, or is outside its window")
	}
	sum, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for jti, seen := range s.proofs {
		if now.Sub(seen) > hosting.ProofMemory {
			delete(s.proofs, jti)
		}
	}
	if _, seen := s.proofs[claims.JTI]; seen {
		return "", errors.New("the proof's jti was seen")
	}
	s.proofs[claims.JTI] = now
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

func (s *hostingServer) limiter(subject string) *rate.Limiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.limits[subject]
	if !ok {
		l = rate.NewLimiter(rate.Every(HostingEvery), HostingBurst)
		s.limits[subject] = l
	}
	return l
}

// assignment answers at once where the cursor asked after is not the current one, and otherwise holds
// the request up to its wait, answering on a change (ASSIGN-1, ASSIGN-2).
func (s *hostingServer) assignment(w http.ResponseWriter, r *http.Request, session HostingSession) {
	if !noBody(w, r) {
		return
	}
	query := r.URL.Query()
	wait := hosting.DefaultWait
	for name, values := range query {
		switch {
		case len(values) != 1:
			refuseHost(w, http.StatusBadRequest, hosting.CodeInvalid, "a query parameter is given more than once")
			return
		case name == hosting.QueryAfter:
		case name == hosting.QueryWait:
			seconds, err := strconv.Atoi(values[0])
			if err != nil || seconds < 0 || seconds > int(hosting.MaxWait/time.Second) {
				refuseHost(w, http.StatusBadRequest, hosting.CodeInvalid, "wait is not a whole number of seconds from 0 to 50")
				return
			}
			wait = time.Duration(seconds) * time.Second
		default:
			refuseHost(w, http.StatusBadRequest, hosting.CodeInvalid, "no such query parameter: "+name)
			return
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	answered, changed := session.Place.Assignment()
	for query.Has(hosting.QueryAfter) && query.Get(hosting.QueryAfter) == answered.Cursor {
		select {
		case <-changed:
			answered, changed = session.Place.Assignment()
			continue
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
		break
	}
	answer(w, http.StatusOK, answered)
}

// report takes one Bot's report (REP-1).
func (s *hostingServer) report(w http.ResponseWriter, r *http.Request, session HostingSession) {
	name := r.PathValue("name")
	var body hosting.Report
	if !assignedBody(w, r, session, name, maxReportBytes, &body, func() error { return hosting.CheckReport(body) }) {
		return
	}
	taken(w, session.Place.ReportAvailability(session.Instance, name, body))
}

// task takes one report of a Bot's task (TASK-1).
func (s *hostingServer) task(w http.ResponseWriter, r *http.Request, session HostingSession) {
	name, id := r.PathValue("name"), r.PathValue("task")
	var body hosting.Task
	if !assignedBody(w, r, session, name, maxTaskBytes, &body, func() error { return hosting.CheckTask(id, body) }) {
		return
	}
	taken(w, session.Place.ReportTask(session.Instance, name, id, body))
}

// assignedBody reads the body of a call about the Bot name into body, refusing a Bot the instance is
// not assigned before reading anything of it, and a body check refuses.
func assignedBody(w http.ResponseWriter, r *http.Request, session HostingSession, name string, limit int64, body any, check func() error) bool {
	assignment, _ := session.Place.Assignment()
	assigned := false
	for _, b := range assignment.Bots {
		var head struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		assigned = assigned || json.Unmarshal(b.Bot, &head) == nil && head.Metadata.Name == name
	}
	if !assigned {
		refuseHost(w, http.StatusForbidden, hosting.CodeUnknownBot, "the place assigned the instance no such bot")
		return false
	}
	err := decodeWhole(http.MaxBytesReader(w, r.Body, limit), body)
	if err == nil {
		err = check()
	}
	if err != nil {
		refuseHost(w, http.StatusBadRequest, hosting.CodeInvalid, "the body is not what the call takes: "+err.Error())
		return false
	}
	return true
}

// taken answers a report the place took. The Bot may have left the assignment, or the instance ended,
// while the body was read.
func taken(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNoHost):
		challenge(w, hosting.CodeInvalidCredential, "the credential's instance does not run")
	case errors.Is(err, ErrNotFound):
		refuseHost(w, http.StatusForbidden, hosting.CodeUnknownBot, "the place assigned the instance no such bot")
	case err != nil:
		refuseHost(w, http.StatusServiceUnavailable, hosting.CodeTemporarilyUnavailable, "the place did not take the report")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// noBody refuses a request whose body is not empty or {} (T-2).
func noBody(w http.ResponseWriter, r *http.Request) bool {
	read, err := io.ReadAll(io.LimitReader(r.Body, maxReportBytes))
	if err == nil && len(bytes.TrimSpace(read)) > 0 {
		err = decodeWhole(bytes.NewReader(read), &struct{}{})
	}
	if err != nil {
		refuseHost(w, http.StatusBadRequest, hosting.CodeInvalid, "the call takes no body")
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
		return errors.Join(errors.New("data after the body"), err)
	}
	return nil
}

// challenge refuses with 401 and the DPoP challenge (PROOF-1).
func challenge(w http.ResponseWriter, code hosting.Code, description string) {
	w.Header().Set(hosting.HeaderAuthenticate, fmt.Sprintf(`DPoP error=%q, algs="ES256"`, code))
	refuseHost(w, http.StatusUnauthorized, code, description)
}

func refuseHost(w http.ResponseWriter, status int, code hosting.Code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	answer(w, status, hosting.ErrorBody{Error: code, Description: description})
}

// ListenHosting listens for the host child on a loopback port, over TLS 1.3 with a certificate made
// now and held in memory (T-1). It answers the URL the child dials and the PEM it trusts.
func ListenHosting(now time.Time) (listener net.Listener, origin string, trust []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", nil, fmt.Errorf("make the hosting key: %w", err)
	}
	// The certificate lasts as long as the process that holds its key, so its end is set past any.
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "garam-bot daemon hosting"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, "", nil, fmt.Errorf("make the hosting certificate: %w", err)
	}
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", nil, fmt.Errorf("listen for the host child: %w", err)
	}
	listener = tls.NewListener(tcp, &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	return listener, "https://" + tcp.Addr().String(), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
