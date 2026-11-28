package certificate_test

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
)

const issuedName = "gateway.ns.svc"

func TestIssue_MakesACertificateItsBundleAloneVerifiesForItsNamesWhileValid(t *testing.T) {
	now := time.Now()
	issued, err := certificate.Issue("gateway", []string{issuedName}, now, time.Hour)
	require.NoError(t, err)
	other, err := certificate.Issue("gateway", []string{issuedName}, now, time.Hour)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certificate.Bundle(issued)))
	verify := func(name string, at time.Time) error {
		_, err := issued.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: at})
		return err
	}

	require.NoError(t, verify(issuedName, now), "control: its name, while it is valid")
	assert.Error(t, verify("another.ns.svc", now), "a name it is not issued for")
	assert.Error(t, verify(issuedName, now.Add(time.Hour+time.Second)), "past its validity")
	_, err = other.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: issuedName, CurrentTime: now})
	assert.Error(t, err, "another certificate of the same names is not verified by the bundle")
	assert.Len(t, certificate.Bundle(issued, other), len(certificate.Bundle(issued))+len(certificate.Bundle(other)),
		"a bundle is each certificate's PEM, in order")
}
