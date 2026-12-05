package naruworkspace_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/garamsh/naru/lib/machineapi"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/pkg/naruworkspace"
)

// livePrefix names the environment of the live run (README.md, "Running against a real naru").
const livePrefix = "NARU_LIVE_"

// liveSettings is what the live run is given about one naru fleet.
type liveSettings struct {
	url, tokenFile, zone, image, stateDir, proxyAddress string
	roots, proxyRoots                                   *x509.CertPool
	memoryBytes, rootDiskBytes                          uint64
	alias                                               *liveAlias
}

// liveAlias is the hostname the run publishes as an alias, with the pair the proxy serves it with.
type liveAlias struct {
	hostname, certificate, key string
	roots                      *x509.CertPool
	leaf                       *x509.Certificate
}

// readLiveSettings reads the environment through getenv. It answers nil where no required variable
// and no alias variable is set, and an error where only part of them is.
func readLiveSettings(getenv func(string) string) (*liveSettings, error) {
	get := func(name string) string { return getenv(livePrefix + name) }
	required := []string{"URL", "TOKEN_FILE", "ROOTS_FILE", "ZONE", "IMAGE", "STATE_DIR", "PROXY_ADDRESS"}
	aliasNames := []string{"ALIAS_HOSTNAME", "ALIAS_CERT_FILE", "ALIAS_KEY_FILE"}
	missing := func(names []string) (out []string) {
		for _, n := range names {
			if get(n) == "" {
				out = append(out, livePrefix+n)
			}
		}
		return out
	}
	noAlias := len(missing(aliasNames)) == len(aliasNames)
	if len(missing(required)) == len(required) && noAlias {
		return nil, nil
	}
	if m := missing(required); len(m) > 0 {
		return nil, fmt.Errorf("not set: %s", strings.Join(m, ", "))
	}
	if m := missing(aliasNames); len(m) > 0 && !noAlias {
		return nil, fmt.Errorf("the alias check takes all three variables or none; not set: %s", strings.Join(m, ", "))
	}
	// The test runs in the package's directory, so a relative path would name another file.
	for _, n := range []string{"TOKEN_FILE", "ROOTS_FILE", "STATE_DIR", "PROXY_ROOTS_FILE", "ALIAS_CERT_FILE", "ALIAS_KEY_FILE"} {
		if v := get(n); v != "" && !filepath.IsAbs(v) {
			return nil, fmt.Errorf("%s%s must be an absolute path", livePrefix, n)
		}
	}
	s := &liveSettings{
		url: get("URL"), tokenFile: get("TOKEN_FILE"), zone: get("ZONE"), image: get("IMAGE"),
		stateDir: get("STATE_DIR"), proxyAddress: get("PROXY_ADDRESS"),
		memoryBytes: 256 << 20, rootDiskBytes: 1 << 30,
	}
	for n, into := range map[string]*uint64{"MEMORY_BYTES": &s.memoryBytes, "ROOT_DISK_BYTES": &s.rootDiskBytes} {
		if v := get(n); v != "" {
			parsed, err := strconv.ParseUint(v, 10, 64)
			if err != nil || parsed == 0 {
				return nil, fmt.Errorf("%s%s is not a number of bytes above zero", livePrefix, n)
			}
			*into = parsed
		}
	}
	var err error
	if s.roots, _, err = readPool(get("ROOTS_FILE")); err != nil {
		return nil, err
	}
	if f := get("PROXY_ROOTS_FILE"); f != "" {
		if s.proxyRoots, _, err = readPool(f); err != nil {
			return nil, err
		}
	}
	if noAlias {
		return s, nil
	}
	a := &liveAlias{hostname: get("ALIAS_HOSTNAME")}
	if a.roots, a.leaf, err = readPool(get("ALIAS_CERT_FILE")); err != nil {
		return nil, err
	}
	cert, err := os.ReadFile(get("ALIAS_CERT_FILE"))
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(get("ALIAS_KEY_FILE"))
	if err != nil {
		return nil, err
	}
	a.certificate, a.key = string(cert), string(key)
	s.alias = a

	return s, nil
}

// readPool reads a PEM file of certificates as a pool, and answers its first certificate.
func readPool(path string) (*x509.CertPool, *x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	pool := x509.NewCertPool()
	var first *x509.Certificate
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		pool.AddCert(cert)
		if first == nil {
			first = cert
		}
	}
	if first == nil {
		return nil, nil, fmt.Errorf("%s holds no PEM certificate", path)
	}

	return pool, first, nil
}

// config is the provider's configuration for s, its credential kept in the state directory.
func (s *liveSettings) config() naruworkspace.Config {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	return naruworkspace.Config{
		URL:           s.url,
		Roots:         s.roots,
		TokenFile:     s.tokenFile,
		Store:         dirStore(s.stateDir),
		ProxyAddress:  s.proxyAddress,
		ProxyRoots:    s.proxyRoots,
		RootDiskBytes: s.rootDiskBytes,
		Warn:          func(message string) { log.Warn(message) },
		Log:           log,
	}
}

func (s *liveSettings) resources() v1alpha1.Resources {
	return v1alpha1.Resources{CPU: 1, MemoryBytes: s.memoryBytes, DiskBytes: 1 << 30}
}

// dirStore is a CredentialStore in one file of a directory, readable by its owner alone, so a later
// run holds the certificate an earlier one registered for and presents no token.
type dirStore string

const (
	keyBlock         = "EC PRIVATE KEY"
	certificateBlock = "CERTIFICATE"
	attemptedBlock   = "ATTEMPTED TOKEN SHA256"
)

func (d dirStore) path() string { return filepath.Join(string(d), "caller.pem") }

func (d dirStore) Load(context.Context) (naruworkspace.Credential, error) {
	var c naruworkspace.Credential
	data, err := os.ReadFile(d.path())
	if errors.Is(err, fs.ErrNotExist) {
		return c, naruworkspace.ErrNoCredential
	}
	if err != nil {
		return c, err
	}
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		switch block.Type {
		case keyBlock:
			if c.Key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
				return c, fmt.Errorf("%s: %w", d.path(), err)
			}
		case certificateBlock:
			c.Certificate = block.Bytes
		case attemptedBlock:
			c.Attempted = string(block.Bytes)
		}
	}
	if c.Key == nil && c.Attempted == "" {
		return c, naruworkspace.ErrNoCredential
	}

	return c, nil
}

func (d dirStore) Save(_ context.Context, c naruworkspace.Credential) error {
	var out bytes.Buffer
	blocks := []*pem.Block{}
	if c.Key != nil {
		der, err := x509.MarshalECPrivateKey(c.Key)
		if err != nil {
			return err
		}
		blocks = append(blocks, &pem.Block{Type: keyBlock, Bytes: der})
	}
	if len(c.Certificate) > 0 {
		blocks = append(blocks, &pem.Block{Type: certificateBlock, Bytes: c.Certificate})
	}
	if c.Attempted != "" {
		blocks = append(blocks, &pem.Block{Type: attemptedBlock, Bytes: []byte(c.Attempted)})
	}
	for _, b := range blocks {
		if err := pem.Encode(&out, b); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	// Renamed into place, so an interrupted write keeps the credential held before. CreateTemp
	// makes the file with mode 0600.
	f, err := os.CreateTemp(string(d), "caller-*")
	if err != nil {
		return err
	}
	_, err = f.Write(out.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}

	return os.Rename(f.Name(), d.path())
}

// callerClient is a Machine API client with the certificate the provider registered for, for what
// the provider does not do: reading a Machine's id and publishing an alias.
func (s *liveSettings) callerClient(t *testing.T) *machineapi.Client {
	t.Helper()
	cred, err := dirStore(s.stateDir).Load(t.Context())
	require.NoError(t, err)
	api, err := machineapi.New(s.url, &http.Client{
		Timeout: time.Minute,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{
			RootCAs: s.roots, MinVersion: tls.VersionTLS13,
			Certificates: []tls.Certificate{{Certificate: [][]byte{cred.Certificate}, PrivateKey: cred.Key}},
		}},
	})
	require.NoError(t, err)

	return api
}

// liveWait bounds each wait of the lifecycle check: a phase, or a name starting or ceasing to answer.
const liveWait = 5 * time.Minute

// eventually calls check until it answers nil, and fails the test with its last error at liveWait.
func eventually(t *testing.T, what string, every time.Duration, check func(context.Context) error) {
	t.Helper()
	deadline := time.Now().Add(liveWait)
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		err := check(ctx)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s: %v", what, liveWait, err)
		}
		time.Sleep(every)
	}
}

// echo sends bytes of its own on conn and reads them back, as the conformance image's port does.
func echo(conn net.Conn) error {
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	sent := []byte(rand.Text())
	if _, err := conn.Write(sent); err != nil {
		return err
	}
	got := make([]byte, len(sent))
	if _, err := io.ReadFull(conn, got); err != nil {
		return err
	}
	if !bytes.Equal(got, sent) {
		return errors.New("the bytes read back are not the bytes sent")
	}

	return nil
}

// aliasAnswers dials naru-proxy with the alias as SNI, requires the certificate given for it, and
// echoes through it.
func (s *liveSettings) aliasAnswers(ctx context.Context) error {
	d := tls.Dialer{Config: &tls.Config{ServerName: s.alias.hostname, RootCAs: s.alias.roots, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", s.proxyAddress)
	if err != nil {
		return err
	}
	tlsConn, ok := conn.(*tls.Conn)
	if !ok || !tlsConn.ConnectionState().PeerCertificates[0].Equal(s.alias.leaf) {
		return errors.Join(errors.New("the proxy served another certificate than the alias's"), conn.Close())
	}

	return echo(conn)
}

// liveLifecycle is naru#378's criterion 7 on the fleet s names, through p: a workspace is created,
// stopped, started and deleted, its stable name answers through naru-proxy, and so does the alias
// where s names one. Each step it passed is logged on a line starting "criterion7:".
func liveLifecycle(t *testing.T, s *liveSettings, p *naruworkspace.Provider) {
	t.Helper()
	api := s.callerClient(t)
	suffix := make([]byte, 5)
	_, _ = rand.Read(suffix)
	name := v1alpha1.Name("criterion7-" + hex.EncodeToString(suffix))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		// An alias goes with its Machine.
		if err := p.Delete(ctx, name); err != nil {
			t.Errorf("delete %s after the check: %v", name, err)
		}
	})
	passed := func(format string, args ...any) { t.Helper(); t.Logf("criterion7: "+format, args...) }
	phase := func(want v1alpha1.Phase) {
		t.Helper()
		eventually(t, string(name)+" reaching "+string(want), time.Second, func(ctx context.Context) error {
			w, err := p.Get(ctx, name)
			if err == nil && w.Status.Phase != want {
				err = fmt.Errorf("phase %s, reason %q", w.Status.Phase, w.Status.Reason)
			}
			return err
		})
	}
	stableName := func() {
		t.Helper()
		eventually(t, "the stable name answering", 2*time.Second, func(ctx context.Context) error {
			conn, err := p.Dial(ctx, name, conformance.EchoPort)
			if err != nil {
				return err
			}
			return echo(conn)
		})
	}
	aliasName := func() {
		t.Helper()
		if s.alias == nil {
			return
		}
		eventually(t, "the alias answering", 2*time.Second, s.aliasAnswers)
		passed("alias %s answered through naru-proxy with its certificate", s.alias.hostname)
	}

	_, created, err := p.Create(t.Context(), name, v1alpha1.Spec{
		Image: s.image, Resources: s.resources(), Ports: []uint16{conformance.EchoPort},
	})
	require.NoError(t, err)
	require.True(t, created)
	phase(v1alpha1.PhaseRunning)
	m, err := api.Machine(t.Context(), string(name))
	require.NoError(t, err)
	require.Equal(t, machineapi.StableName(m.ID, "", s.zone), m.Status.Address.Name, "the Machine's stable name in the zone")
	passed("create: workspace %s is Running as Machine %s", name, m.ID)
	// The one port of the run is the default service of the Machine.
	sni := machineapi.StableName(m.ID, "", s.zone)
	stableName()
	passed("stable name %s answered through naru-proxy", sni)

	if s.alias == nil {
		passed("alias: SKIPPED, %sALIAS_HOSTNAME, _CERT_FILE and _KEY_FILE are not set", livePrefix)
	} else {
		_, fresh, err := api.PutAlias(t.Context(), s.alias.hostname, machineapi.AliasRequest{
			Machine: string(name), Service: "p" + strconv.Itoa(int(conformance.EchoPort)),
			Certificate: s.alias.certificate, Key: s.alias.key,
		})
		require.NoError(t, err, "publish the alias")
		require.True(t, fresh, "the alias existed before the run published it")
		aliasName()
	}

	_, err = p.Stop(t.Context(), name, 10*time.Second)
	require.NoError(t, err)
	phase(v1alpha1.PhaseStopped)
	passed("stop: Stopped")
	_, err = p.Start(t.Context(), name)
	require.NoError(t, err)
	phase(v1alpha1.PhaseRunning)
	stableName()
	passed("start: Running, and stable name %s answered again", sni)
	aliasName()

	alias := "skipped"
	if s.alias != nil {
		require.NoError(t, api.DeleteAlias(t.Context(), s.alias.hostname))
		eventually(t, "the deleted alias ceasing to answer", 2*time.Second, func(ctx context.Context) error {
			if s.aliasAnswers(ctx) == nil {
				return errors.New("the alias still answers")
			}
			return nil
		})
		// The proxy still serves the stable name, so it is the alias that went and not the proxy.
		stableName()
		alias = s.alias.hostname
		passed("alias %s deleted and no longer answers", alias)
	}

	require.NoError(t, p.Delete(t.Context(), name))
	eventually(t, string(name)+" being gone", time.Second, func(ctx context.Context) error {
		if _, err := p.Get(ctx, name); !errors.Is(err, v1alpha1.ErrNotFound) {
			return fmt.Errorf("the provider's Get answers %v", err)
		}
		_, err := api.Machine(ctx, string(name))
		var refusal *machineapi.Error
		if !errors.As(err, &refusal) || refusal.Code != machineapi.CodeNotFound {
			return fmt.Errorf("the Machine API answers %v", err)
		}
		return nil
	})
	passed("delete: gone from the provider and the Machine API")
	passed("PASS create stop start delete, stable-name=%s, alias=%s", sni, alias)
}

// TestLive runs the lifecycle check and interface 3's suite against a real naru fleet, given by the
// NARU_LIVE_* environment (`make conformance-naru-live`). It skips where none of it is set.
func TestLive(t *testing.T) {
	s, err := readLiveSettings(os.Getenv)
	require.NoError(t, err)
	if s == nil {
		t.Skip("no NARU_LIVE_* variable is set (README.md, Running against a real naru)")
	}
	p := run(t, s.config())
	t.Run("criterion7", func(t *testing.T) { liveLifecycle(t, s, p) })
	t.Run("interface3", func(t *testing.T) {
		conformance.Run(t, conformance.Subject{Provider: p, Image: s.image, Resources: s.resources()})
	})
}
