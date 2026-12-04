package naruworkspace_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeAliasPair writes a self-signed certificate and key for hostname into dir.
func writeAliasPair(t *testing.T, dir, hostname string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: hostname}, DNSNames: []string{hostname},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certFile, keyFile = filepath.Join(dir, "alias.crt"), filepath.Join(dir, "alias.key")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))

	return certFile, keyFile
}

// TestLiveLifecycle_Machineapifake runs the live run's lifecycle check, alias included, against
// machineapifake, from the environment an operator gives, and then establishes a second time from
// the state directory with the token file gone.
func TestLiveLifecycle_Machineapifake(t *testing.T) {
	f := newFleet(t)
	dir := t.TempDir()
	base := f.config(&memoryStore{}, nil)
	pemFile := func(name string, cert []byte) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600))
		return path
	}
	certFile, keyFile := writeAliasPair(t, dir, "ws.alias.test")
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	require.NoError(t, err)
	f.proxy.serveAlias("ws.alias.test", &pair)
	env := map[string]string{
		"URL": base.URL, "TOKEN_FILE": base.TokenFile, "ZONE": zone, "IMAGE": image,
		"STATE_DIR": filepath.Join(dir, "state"), "PROXY_ADDRESS": f.proxy.addr,
		"ROOTS_FILE":       pemFile("orch.crt", f.orchLeaf.Raw),
		"PROXY_ROOTS_FILE": pemFile("proxy.crt", f.proxy.leaf.Raw),
		"ALIAS_HOSTNAME":   "ws.alias.test", "ALIAS_CERT_FILE": certFile, "ALIAS_KEY_FILE": keyFile,
	}
	s, err := readLiveSettings(func(name string) string { return env[name[len(livePrefix):]] })
	require.NoError(t, err)

	liveLifecycle(t, s, run(t, s.config()))

	require.NoError(t, os.Remove(base.TokenFile))
	run(t, s.config())
	info, err := os.Stat(dirStore(s.stateDir).path())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestReadLiveSettings(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "nothing set skips"},
		{name: "part of the fleet is refused", env: map[string]string{"NARU_LIVE_URL": "https://orch.test"}, want: "NARU_LIVE_TOKEN_FILE"},
		{name: "an alias without a fleet is refused", env: map[string]string{"NARU_LIVE_ALIAS_HOSTNAME": "ws.alias.test"}, want: "NARU_LIVE_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := readLiveSettings(func(name string) string { return tt.env[name] })

			assert.Nil(t, s)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
