package reference

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const usage = `usage: bot-token-reference --dir DIR <subcommand> [arguments]

  serve [--listen ADDR]
  credential NAMESPACE NAME | credential --host HOST [--audience AUDIENCE] [--also-audience AUDIENCE] [--expired] [--lifetime DURATION] [--before-start]
  bot NAMESPACE NAME --owner garam|cluster
  host HOST NAMESPACE [--bot NAME]...
  binding ACCESS_TOKEN
`

// Main runs one subcommand: serve, or a fixture subcommand printing its answer as JSON. It answers the
// process's exit status.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("bot-token-reference", flag.ContinueOnError)
	global.SetOutput(stderr)
	dir := global.String("dir", "", "the directory serve and the fixture subcommands share")
	if err := global.Parse(args); err != nil || *dir == "" || global.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	name, rest := global.Arg(0), global.Args()[1:]
	var answer any
	var err error
	switch name {
	case "serve":
		err = serve(ctx, *dir, rest, stdout, stderr)
	case "credential":
		answer, err = credential(*dir, rest)
	case "bot":
		answer, err = bot(*dir, rest)
	case "host":
		answer, err = host(*dir, rest)
	case "binding":
		answer, err = binding(*dir, rest)
	default:
		err = usageError(fmt.Sprintf("unknown subcommand %q", name))
	}
	var usageErr usageError
	switch {
	case errors.As(err, &usageErr):
		_, _ = fmt.Fprintf(stderr, "%s\n%s", usageErr, usage)
		return 2
	case err != nil:
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	case answer != nil:
		_ = json.NewEncoder(stdout).Encode(answer)
	}
	return 0
}

// usageError is a command line Main cannot run.
type usageError string

func (e usageError) Error() string { return string(e) }

// Ready is the line serve prints once it accepts.
type Ready struct {
	BaseURL   string `json:"baseUrl"`
	TrustFile string `json:"trustFile"`
}

func serve(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:0", "the address the protocol is served at")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return usageError("serve takes only --listen")
	}
	serving, certificate, err := servingCertificate()
	if err != nil {
		return err
	}
	credentialKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	encodedKey, err := x509.MarshalPKCS8PrivateKey(credentialKey)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen at %s: %w", *listen, err)
	}
	baseURL := "https://" + listener.Addr().String()
	trust := filepath.Join(dir, TrustFile)
	// A credential's iat is in whole seconds.
	started := time.Now().Truncate(time.Second)
	for path, content := range map[string][]byte{
		filepath.Join(dir, StartedFile):       []byte(strconv.FormatInt(started.Unix(), 10) + "\n"),
		trust:                                 pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}),
		filepath.Join(dir, URLFile):           []byte(baseURL + "\n"),
		filepath.Join(dir, CredentialKeyFile): pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			_ = listener.Close()
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	server := &http.Server{
		Handler:           newServer(dir, baseURL, &credentialKey.PublicKey, started).handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{serving}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 10 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ServeTLS(listener, "", "") }()
	if err := json.NewEncoder(stdout).Encode(Ready{BaseURL: baseURL, TrustFile: trust}); err != nil {
		return fmt.Errorf("print the ready line: %w", err)
	}
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// servingCertificate is a certificate for 127.0.0.1 and localhost that signs itself, and its DER.
func servingCertificate() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "bot-token-reference"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der, nil
}

// CredentialAnswer is what the credential subcommand prints.
type CredentialAnswer struct {
	Credential string `json:"credential"`
}

// credential signs a place credential naming the bot namespace/name, or with --host the host instance
// HOST, as the place issues one.
func credential(dir string, args []string) (any, error) {
	flags := flag.NewFlagSet("credential", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	hostOf := flags.String("host", "", "")
	audience := flags.String("audience", Audience, "")
	alsoAudience := flags.String("also-audience", "", "")
	expired := flags.Bool("expired", false, "")
	lifetime := flags.Duration("lifetime", 10*time.Minute, "")
	beforeStart := flags.Bool("before-start", false, "")
	positional, err := parseInterleaved(flags, args)
	subject := strings.Join(positional, "/")
	if *hostOf != "" {
		subject = hostSubject + *hostOf
	}
	if err != nil || len(positional) != 2 && *hostOf == "" || len(positional) != 0 && *hostOf != "" {
		return nil, usageError("credential takes NAMESPACE NAME or --host HOST, --audience, --also-audience, --expired, --lifetime and --before-start")
	}
	read, err := os.ReadFile(filepath.Join(dir, CredentialKeyFile))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(read)
	if block == nil {
		return nil, fmt.Errorf("%s holds no PEM key", CredentialKeyFile)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "reference"))
	if err != nil {
		return nil, err
	}
	audiences := jwt.Audience{*audience}
	if *alsoAudience != "" {
		audiences = append(audiences, *alsoAudience)
	}
	now := time.Now()
	expiry := now.Add(*lifetime)
	switch {
	case *expired:
		now, expiry = now.Add(-20*time.Minute), now.Add(-10*time.Minute)
	case *beforeStart:
		started, err := readStarted(dir)
		if err != nil {
			return nil, err
		}
		// Issued a second before the server started, and alive for ten minutes from now.
		now, expiry = started.Add(-time.Second), time.Now().Add(10*time.Minute)
	}
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: issuer, Subject: subject, Audience: audiences,
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(expiry),
		ID: rand.Text(),
	}).Serialize()
	if err != nil {
		return nil, err
	}
	return CredentialAnswer{Credential: raw}, nil
}

// readStarted is when the server in dir started.
func readStarted(dir string) (time.Time, error) {
	read, err := os.ReadFile(filepath.Join(dir, StartedFile))
	if err != nil {
		return time.Time{}, err
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(read)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", StartedFile, err)
	}
	return time.Unix(seconds, 0), nil
}

// bot places namespace/name at the place, owned as --owner says.
func bot(dir string, args []string) (any, error) {
	flags := flag.NewFlagSet("bot", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	owner := flags.String("owner", "", "")
	positional, err := parseInterleaved(flags, args)
	if err != nil || len(positional) != 2 || (Owner(*owner) != OwnerGaram && Owner(*owner) != OwnerCluster) {
		return nil, usageError("bot takes NAMESPACE NAME and --owner garam|cluster")
	}
	bots, err := readBots(dir)
	if err != nil {
		return nil, err
	}
	bots[positional[0]+"/"+positional[1]] = Owner(*owner)
	if err := writeWhole(dir, BotsFile, bots); err != nil {
		return nil, err
	}
	return map[string]string{"namespace": positional[0], "name": positional[1], "owner": *owner}, nil
}

// stringList is a flag taken more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// host makes HOST a host instance of interface 9 whose Bots are of NAMESPACE, assigned the bots each
// --bot names and no other, as the place's assignment does (BOT-3). A host made again replaces its
// assignment.
func host(dir string, args []string) (any, error) {
	flags := flag.NewFlagSet("host", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var assigned stringList
	flags.Var(&assigned, "bot", "")
	positional, err := parseInterleaved(flags, args)
	if err != nil || len(positional) != 2 {
		return nil, usageError("host takes HOST NAMESPACE and --bot NAME")
	}
	hosts, err := readHosts(dir)
	if err != nil {
		return nil, err
	}
	hosts[positional[0]] = Host{Namespace: positional[1], Bots: assigned}
	if err := writeWhole(dir, HostsFile, hosts); err != nil {
		return nil, err
	}
	return map[string]any{"host": positional[0], "namespace": positional[1], "bots": []string(assigned)}, nil
}

// writeWhole writes value to dir/name as JSON, by a rename, so the server never reads a partial file.
func writeWhole(dir, name string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged.Name()) }()
	if _, err := io.Copy(staged, bytes.NewReader(encoded)); err != nil {
		_ = staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	return os.Rename(staged.Name(), filepath.Join(dir, name))
}

// BindingAnswer is what the binding subcommand prints: the RFC 7638 thumbprint of the key a token is
// bound to.
type BindingAnswer struct {
	JKT string `json:"jkt"`
}

func binding(dir string, args []string) (any, error) {
	if len(args) != 1 {
		return nil, usageError("binding takes ACCESS_TOKEN")
	}
	read, err := os.ReadFile(filepath.Join(dir, BindingsDir, bindingName(args[0])))
	if err != nil {
		return nil, fmt.Errorf("no token of that value was answered: %w", err)
	}
	return BindingAnswer{JKT: string(read)}, nil
}

// parseInterleaved parses flags wherever they stand among the positional arguments.
func parseInterleaved(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
}
