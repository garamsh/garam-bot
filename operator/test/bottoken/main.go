//go:build e2e

// Command bottoken serves the connector's interface 6, internal/bottoken, over stand-ins for the API
// server's keys and Pods, the applied Bots and garam, and is the fixture interface 6's server suite
// drives it by (api/bot-token/v1alpha1/conformance.md). It is built for that run alone, under the build
// tag e2e, and no release carries it.
//
//	bottoken --dir DIR serve
//	bottoken --dir DIR <fixture subcommand> [arguments]
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/garamsh/garam-bot/operator/internal/bottoken"
)

// The files serve and the fixture subcommands share in the directory.
const (
	urlFile     = "url"
	trustFile   = "ca.pem"
	controlFile = "control"
	keyFile     = "issuer-key.pem"
	startedFile = "started"
)

const (
	issuerURL = "https://kubernetes.default.svc.cluster.local"
	keyID     = "harness"
	record    = "grn:conformance/iam/cluster/harness"
	actor     = "harness-cluster-token"
	nonce     = "harness-nonce"
	// namespaces is how many conformance-<n> namespaces, and their -other ones, the connector watches.
	namespaces = 50
	// startedBefore is how long before it really started the service takes itself to have, so that a
	// credential can be expired, or issued before the start, and be refused for that alone.
	startedBefore = 30 * time.Minute
	// The member of garam's refusals and of the fixture's bot answer the harness writes often.
	errorKey = "error"
	nameKey  = "name"
	// credentialLife is the life of a credential the fixture issues unasked.
	credentialLife = 10 * time.Minute
)

// notHosting is the fixture's answer for a host of Bots (conformance.md §The fixture).
var notHosting = map[string]string{"cannotModel": "the connector serves no host of Bots until garam-bot#1357"}

func main() {
	dir := flag.String("dir", "", "the directory serve and the fixture subcommands share")
	flag.Parse()
	if *dir == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: bottoken --dir DIR serve | <fixture subcommand> [arguments]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	var answer []byte
	switch flag.Arg(0) {
	case "serve":
		err = serve(ctx, *dir)
	case "credential":
		answer, err = credential(*dir, flag.Args()[1:])
	default:
		answer, err = forward(ctx, *dir, flag.Args())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, _ = os.Stdout.Write(answer)
}

func serve(ctx context.Context, dir string) error {
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(issuerKey)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	controlListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return err
	}
	started := time.Now().Add(-startedBefore).Truncate(time.Second)
	for name, content := range map[string][]byte{
		urlFile:     []byte("https://localhost:" + port + "\n"),
		controlFile: []byte("http://" + controlListener.Addr().String() + "\n"),
		keyFile:     pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}),
		startedFile: []byte(strconv.FormatInt(started.Unix(), 10) + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}

	p := &place{key: &issuerKey.PublicKey, applied: map[bottoken.Bot]bottoken.Applied{},
		pods: map[bottoken.Bot]bottoken.Pod{}}
	g := &garam{bound: map[string]string{}}
	mint := httptest.NewTLSServer(g)
	defer mint.Close()
	watched := make([]string, 0, 2*namespaces)
	for n := range namespaces {
		namespace := fmt.Sprintf("conformance-%d", n+1)
		watched = append(watched, namespace, namespace+"-other")
	}
	// The service reads its start from its clock as it is built, and the real time after.
	var built atomic.Bool
	published := &trust{path: filepath.Join(dir, trustFile), done: make(chan struct{})}
	service := bottoken.NewService(bottoken.Config{
		Record: record, Namespaces: watched, Keys: p, Bots: p, Pods: p, Trust: published,
		HTTP:       mint.Client(),
		TokenURL:   func() string { return mint.URL + "/oauth/token" },
		Actor:      func(context.Context) (string, error) { return actor, nil },
		Invalidate: func(string) {},
		DNSNames:   []string{"localhost"},
		Now: func() time.Time {
			if built.Load() {
				return time.Now()
			}
			return started
		},
	})
	built.Store(true)

	control := &http.Server{Handler: control(p, g), ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failed := make(chan error, 2)
	go func() { failed <- service.Serve(ctx, listener) }()
	go func() { failed <- control.Serve(controlListener) }()
	select {
	case <-published.done:
		fmt.Println(`{"ready":true}`)
	case err = <-failed:
		return err
	}
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	_ = control.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// trust writes the serving certificates where the suite reads them, and closes done once it has.
type trust struct {
	path string
	once sync.Once
	done chan struct{}
}

func (t *trust) Publish(_ context.Context, bundle []byte) error {
	if err := os.WriteFile(t.path, bundle, 0o600); err != nil {
		return err
	}
	t.once.Do(func() { close(t.done) })
	return nil
}

// place stands in for the API server's keys and Pods and the Bots the connector applied.
type place struct {
	key *ecdsa.PublicKey

	mu      sync.Mutex
	applied map[bottoken.Bot]bottoken.Applied
	// pods is the one Pod of each Bot placed, by the Bot's name.
	pods map[bottoken.Bot]bottoken.Pod
}

func (p *place) Keys(context.Context) (bottoken.Issuer, error) {
	return bottoken.Issuer{URL: issuerURL, Keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
		{Key: p.key, KeyID: keyID, Algorithm: string(jose.ES256), Use: "sig"},
	}}}, nil
}

func (p *place) Applied(bot bottoken.Bot) (bottoken.Applied, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	applied, ok := p.applied[bot]
	return applied, ok
}

func (p *place) Pod(_ context.Context, namespace, name string) (bottoken.Pod, bool, error) {
	bot, ok := strings.CutSuffix(name, "-0")
	if !ok {
		return bottoken.Pod{}, false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pod, found := p.pods[bottoken.Bot{Namespace: namespace, Name: bot}]
	return pod, found, nil
}

func podName(bot bottoken.Bot) string { return bot.Name + "-0" }
func podUID(bot bottoken.Bot) string  { return "pod-" + bot.Namespace + "-" + bot.Name }

// add places bot with its running Pod. A Bot of the cluster's own is not one the connector applied.
func (p *place) add(args []string) (any, error) {
	if len(args) != 4 || args[2] != "--owner" || (args[3] != "garam" && args[3] != "cluster") {
		return nil, errors.New("bot takes NAMESPACE NAME --owner garam|cluster")
	}
	bot, owner := bottoken.Bot{Namespace: args[0], Name: args[1]}, args[3]
	uid := rand.Text()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pods[bot] = bottoken.Pod{UID: podUID(bot), ServiceAccount: bot.Name, BotUID: uid}
	if owner == "garam" {
		p.applied[bot] = bottoken.Applied{DeclarationID: "decl-" + uid, UID: uid}
	} else {
		delete(p.applied, bot)
	}
	return map[string]string{"namespace": bot.Namespace, nameKey: bot.Name, "owner": owner}, nil
}

// garam stands in for garam's token endpoint: it asks for its nonce and binds each token it answers to
// the key of the proof.
type garam struct {
	mu sync.Mutex
	// bound is each token answered, with the RFC 7638 thumbprint of the key it is bound to.
	bound map[string]string
}

func (g *garam) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("actor_token") != actor {
		writeJSON(w, http.StatusUnauthorized, map[string]string{errorKey: "invalid_client"})
		return
	}
	w.Header().Set("DPoP-Nonce", nonce)
	thumbprint, signed, err := readProof(r.Header.Get("DPoP"))
	switch {
	case err != nil:
		writeJSON(w, http.StatusBadRequest, map[string]string{errorKey: "invalid_dpop_proof"})
	case signed != nonce:
		writeJSON(w, http.StatusBadRequest, map[string]string{errorKey: "use_dpop_nonce"})
	default:
		token := "harness_bot_" + rand.Text()
		g.mu.Lock()
		g.bound[token] = thumbprint
		g.mu.Unlock()
		writeJSON(w, http.StatusOK, bottoken.Token{AccessToken: token, TokenType: "DPoP", ExpiresIn: 3600})
	}
}

// readProof verifies a proof by the key its header carries, and answers that key's thumbprint and the
// proof's nonce.
func readProof(proof string) (string, string, error) {
	signed, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", "", err
	}
	key := signed.Signatures[0].Header.JSONWebKey
	if key == nil {
		return "", "", errors.New("the proof carries no key")
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return "", "", err
	}
	var claims struct {
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", "", err
	}
	sum, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), claims.Nonce, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// control serves the fixture's subcommands on a loopback listener no protocol client is given.
func control(p *place, g *garam) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /fixture", func(w http.ResponseWriter, r *http.Request) {
		var args []string
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil || len(args) == 0 {
			http.Error(w, "the body is the subcommand and its arguments", http.StatusBadRequest)
			return
		}
		var answer any
		var err error
		switch name := args[0]; name {
		case "bot":
			answer, err = p.add(args[1:])
		case "host":
			answer = notHosting
		case "binding":
			g.mu.Lock()
			jkt, ok := g.bound[strings.Join(args[1:], " ")]
			g.mu.Unlock()
			answer = map[string]string{"jkt": jkt}
			if !ok {
				err = errors.New("garam answered no such token")
			}
		default:
			err = fmt.Errorf("unknown subcommand %q", name)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, answer)
	})
	return mux
}

// credential signs a projected ServiceAccount token of the Bot's Pod, as the API server whose keys the
// service reads would.
func credential(dir string, args []string) ([]byte, error) {
	flags := flag.NewFlagSet("credential", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	host := flags.String("host", "", "")
	audience := flags.String("audience", bottoken.DefaultAudience, "")
	also := flags.String("also-audience", "", "")
	expired := flags.Bool("expired", false, "")
	lifetime := flags.Duration("lifetime", credentialLife, "")
	beforeStart := flags.Bool("before-start", false, "")
	var positional []string
	for rest := args; ; {
		if err := flags.Parse(rest); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if *host != "" {
		return json.Marshal(notHosting)
	}
	if len(positional) != 2 {
		return nil, errors.New("credential takes NAMESPACE NAME and its flags")
	}
	bot := bottoken.Bot{Namespace: positional[0], Name: positional[1]}

	read, err := os.ReadFile(filepath.Join(dir, keyFile))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(read)
	if block == nil {
		return nil, errors.New("no issuer key")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	read, err = os.ReadFile(filepath.Join(dir, startedFile))
	if err != nil {
		return nil, err
	}
	started, err := strconv.ParseInt(string(bytes.TrimSpace(read)), 10, 64)
	if err != nil {
		return nil, err
	}

	issued := time.Now()
	expiry := issued.Add(*lifetime)
	switch {
	case *expired:
		// Expired past the service's leeway, and issued after its start.
		issued, expiry = issued.Add(-credentialLife), issued.Add(-time.Minute)
	case *beforeStart:
		issued, expiry = time.Unix(started, 0).Add(-time.Minute), issued.Add(credentialLife)
	}
	audiences := jwt.Audience{*audience}
	if *also != "" {
		audiences = append(audiences, *also)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", keyID))
	if err != nil {
		return nil, err
	}
	signed, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: issuerURL, Subject: "system:serviceaccount:" + bot.Namespace + ":" + bot.Name,
		Audience: audiences, IssuedAt: jwt.NewNumericDate(issued), NotBefore: jwt.NewNumericDate(issued),
		Expiry: jwt.NewNumericDate(expiry), ID: rand.Text(),
	}).Claims(map[string]any{"kubernetes.io": map[string]any{
		"namespace":      bot.Namespace,
		"pod":            map[string]string{"name": podName(bot), "uid": podUID(bot)},
		"serviceaccount": map[string]string{"name": bot.Name},
	}}).Serialize()
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"credential": signed})
}

// forward asks the serving process to run a fixture subcommand.
func forward(ctx context.Context, dir string, args []string) ([]byte, error) {
	read, err := os.ReadFile(filepath.Join(dir, controlFile))
	if err != nil {
		return nil, fmt.Errorf("no server runs from %s: %w", dir, err)
	}
	body, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	at := strings.TrimSpace(string(read)) + "/fixture"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, at, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(answer)))
	}
	return answer, nil
}
