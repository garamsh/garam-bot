package main

import (
	"flag"
	"io"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parsed(t *testing.T, args ...string) options {
	t.Helper()
	var o options
	flags := flag.NewFlagSet("tool-proxy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	o.register(flags)
	require.NoError(t, flags.Parse(args))
	return o
}

func TestOptions_RefuseAProxyWithNoIssuerNamespaceOrSurfacesApart(t *testing.T) {
	whole := []string{"--namespace=garam-tool-proxy", "--issuer=garam-system/garam-connector"}
	require.NoError(t, parsed(t, whole...).check(), "control: the defaults with a namespace and an issuer")
	for name, args := range map[string][]string{
		"no namespace":            {"--issuer=garam-system/garam-connector"},
		"no issuer":               {"--namespace=garam-tool-proxy"},
		"an issuer of no account": append(whole, "--issuer=garam-connector"),
		"an issuer ending in /":   append(whole, "--issuer=garam-system/"),
		"one address for both":    append(whole, "--listen-address=:8443", "--issue-address=:8443"),
		"no issue address":        append(whole, "--issue-address="),
	} {
		assert.Error(t, parsed(t, args...).check(), name)
	}
}

func TestPrefixes_TakeCommaSeparatedCIDRsAndRefuseAnythingElse(t *testing.T) {
	o := parsed(t, "--own-ranges=10.96.0.0/12, 10.244.0.0/16", "--allowed-ranges=203.0.113.7/32")
	assert.Equal(t, prefixes{netip.MustParsePrefix("10.96.0.0/12"), netip.MustParsePrefix("10.244.0.0/16")}, o.own)
	assert.Equal(t, prefixes{netip.MustParsePrefix("203.0.113.7/32")}, o.allowed)
	assert.Equal(t, "10.96.0.0/12,10.244.0.0/16", o.own.String())
	var p prefixes
	for _, raw := range []string{"10.96.0.0", "not-a-cidr", "10.0.0.0/33"} {
		assert.Error(t, p.Set(raw), raw)
	}
	require.NoError(t, p.Set("10.96.0.1/12"))
	assert.Equal(t, netip.MustParsePrefix("10.96.0.0/12"), p[0], "a CIDR is held masked")
}

func TestIssuerSubject_IsTheSubOfTheServiceAccountsTokens(t *testing.T) {
	assert.Equal(t, "system:serviceaccount:garam-system:garam-connector", issuerSubject("garam-system/garam-connector"))
}
