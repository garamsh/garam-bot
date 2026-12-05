package bot

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// NewKey makes a bot's ES256 key, the process's for a host of one and each part's for a host of
// several, which both interface 6's token and interface 7's proofs are bound to (KEY-1). It is held in memory alone, never written or sent.
func NewKey() (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the process's key: %w", err)
	}
	return key, nil
}

// placeTrust is the connector's trust as last read from its file (T-1 of interfaces 6 and 7), or,
// with no file, the certificates a controller binding names.
type placeTrust struct {
	file  string
	pem   []byte
	roots *x509.CertPool
}

// read reads the file again, and answers whether its certificates changed since the last read, so a
// client is built anew to trust them alone. Trust with no file changes on its first read alone.
func (t *placeTrust) read() (bool, error) {
	if t.file == "" {
		if t.roots != nil {
			return false, nil
		}
		if !t.certificates() {
			return false, errors.New("the controller binding's trust holds no PEM certificate")
		}
		return true, nil
	}
	data, err := os.ReadFile(t.file)
	if err != nil {
		return false, fmt.Errorf("read the connector's trust: %w", err)
	}
	if t.roots != nil && bytes.Equal(data, t.pem) {
		return false, nil
	}
	previous := t.pem
	t.pem = data
	if !t.certificates() {
		t.pem = previous
		return false, fmt.Errorf("%s holds no PEM certificate", t.file)
	}
	return true, nil
}

// certificates builds roots from pem, and answers false, leaving roots, where pem holds none.
func (t *placeTrust) certificates() bool {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(t.pem) {
		return false
	}
	t.roots = roots
	return true
}
