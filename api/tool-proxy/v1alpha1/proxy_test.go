package v1alpha1_test

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

func TestParseTokenRequest_TakesOneObjectOfItsMembers(t *testing.T) {
	request, err := v1alpha1.ParseTokenRequest([]byte(` {"tool":"t","uid":"u", "namespace":"ns","name":"bot","subject":"s"}` + "\n"))
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.TokenRequest{Namespace: "ns", Name: "bot", UID: "u", Tool: "t", Subject: "s"}, request)
}

func TestParseTokenRequest_RefusesWhatT3Refuses(t *testing.T) {
	for name, body := range map[string]string{
		"an unknown member": `{"namespace":"ns","name":"bot","uid":"u","tool":"t","scope":"x"}`,
		"another case":      `{"Namespace":"ns","name":"bot","uid":"u","tool":"t"}`,
		"a member twice":    `{"namespace":"ns","name":"bot","uid":"u","tool":"t","tool":"other"}`,
		"trailing data":     `{"namespace":"ns","name":"bot","uid":"u","tool":"t"}x`,
		"two objects":       `{"namespace":"ns","name":"bot","uid":"u","tool":"t"}{}`,
		"not a string":      `{"namespace":"ns","name":"bot","uid":"u","tool":1}`,
		"an array":          `[{"namespace":"ns","name":"bot","uid":"u","tool":"t"}]`,
		"cut short":         `{"namespace":"ns","name":"bot"`,
		"empty":             ``,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := v1alpha1.ParseTokenRequest([]byte(body))
			assert.Error(t, err)
		})
	}
}

func TestTokenRequestCheck_RefusesAMissingMemberAndWhatIsAboveItsBound(t *testing.T) {
	whole := v1alpha1.TokenRequest{Namespace: "ns", Name: "bot", UID: "u", Tool: "t"}
	require.NoError(t, whole.Check(), "control: every member given")
	withSubject := whole
	withSubject.Subject = strings.Repeat("s", v1alpha1.MaxSubjectBytes)
	require.NoError(t, withSubject.Check(), "control: a subject of MaxSubjectBytes")
	long := strings.Repeat("n", v1alpha1.MaxIdentity+1)
	for name, change := range map[string]func(r *v1alpha1.TokenRequest){
		"no namespace":           func(r *v1alpha1.TokenRequest) { r.Namespace = "" },
		"no name":                func(r *v1alpha1.TokenRequest) { r.Name = "" },
		"no uid":                 func(r *v1alpha1.TokenRequest) { r.UID = "" },
		"no tool":                func(r *v1alpha1.TokenRequest) { r.Tool = "" },
		"a uid above its bound":  func(r *v1alpha1.TokenRequest) { r.UID = long },
		"a tool above its bound": func(r *v1alpha1.TokenRequest) { r.Tool = long },
		"a subject above 16 KiB": func(r *v1alpha1.TokenRequest) { r.Subject = strings.Repeat("s", v1alpha1.MaxSubjectBytes+1) },
	} {
		r := whole
		change(&r)
		assert.Error(t, r.Check(), name)
	}
}

func TestIsToolName_TakesInterface1sNamesAlone(t *testing.T) {
	for _, name := range []string{"github", "a", "web-search", "s3", strings.Repeat("a", v1alpha1.MaxToolName)} {
		assert.True(t, v1alpha1.IsToolName(name), name)
	}
	for _, name := range []string{"", "GitHub", "-github", "github-", "git_hub", "git/hub", "%67ithub", ".", "..",
		strings.Repeat("a", v1alpha1.MaxToolName+1)} {
		assert.False(t, v1alpha1.IsToolName(name), name)
	}
}

func TestCheckToolURL_RefusesWhatDECL2HoldsUnavailable(t *testing.T) {
	for _, raw := range []string{"https://mcp.example.com/mcp", "https://localhost:8443/mcp"} {
		assert.NoError(t, v1alpha1.CheckToolURL(raw), raw)
	}
	for _, raw := range []string{
		"http://mcp.example.com/mcp", "https://10.0.0.7/mcp", "https://[::1]:8443/mcp", "https://169.254.169.254/",
		"mcp.example.com/mcp", "https://", "://bad",
		"https://2130706433/mcp", "https://127.1/mcp", "https://0x7f000001/mcp", "https://mcp.example.com./mcp",
		"https://mcp.example.123/mcp",
	} {
		assert.Error(t, v1alpha1.CheckToolURL(raw), raw)
	}
}

func TestCheckDialAddress_RefusesThePlacesOwnNetwork(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("34.118.224.0/20")}
	allowed := []netip.Prefix{netip.MustParsePrefix("127.0.0.2/32")}
	for _, address := range []string{
		// Not global unicast, or private.
		"127.0.0.1", "127.255.0.9", "0.0.0.0", "10.1.2.3", "172.16.0.1", "172.31.255.254", "192.168.1.1",
		"169.254.169.254", "224.0.0.1", "255.255.255.255",
		"::", "::1", "fe80::1", "fe80::1%eth0", "fd00::1", "fc00::1", "ff02::1",
		// Special-purpose, and the place's own.
		"0.1.2.3", "100.64.0.1", "192.0.0.9", "192.0.2.1", "192.88.99.1", "198.18.0.1", "198.19.255.1", "198.51.100.7",
		"203.0.113.5", "240.0.0.1", "100::1", "2001:2::1", "2001:10::1", "2001:20::1", "2001:db8::1", "fec0::1",
		"34.118.230.1",
		// 6to4 and Teredo, refused outright.
		"2002:5db8:d70e::1", "2002:7f00:1::1", "2001:0:4136:e378:8000:63bf:3fff:fdd2",
		// Mapped and embedded IPv4.
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::a00:1", "::7f00:1", "::a9fe:a9fe",
		"64:ff9b:1:abcd::7f00:1", "64:ff9b:1::a9fe:a9fe",
	} {
		assert.Error(t, v1alpha1.CheckDialAddress(netip.MustParseAddr(address), own, allowed), address)
	}
	for _, address := range []string{
		"93.184.215.14", "172.32.0.1", "100.128.0.1", "2606:4700::1111", "127.0.0.2", "::ffff:127.0.0.2",
		// A NAT64 route to a public IPv4 server, in each form.
		"64:ff9b::5db8:d70e", "64:ff9b:1:abcd::5db8:d70e",
	} {
		assert.NoError(t, v1alpha1.CheckDialAddress(netip.MustParseAddr(address), own, allowed), address)
	}
	assert.Error(t, v1alpha1.CheckDialAddress(netip.Addr{}, nil, nil), "the zero address")
}

func TestDialControl_ChecksTheAddressDialed(t *testing.T) {
	control := v1alpha1.DialControl(nil, nil)
	assert.Error(t, control("tcp", "127.0.0.1:443", nil))
	assert.Error(t, control("tcp", "[::ffff:10.0.0.1]:443", nil))
	assert.Error(t, control("tcp", "localhost:443", nil), "a name, not an address")
	assert.NoError(t, control("tcp", "93.184.215.14:443", nil))
}

func TestBearerToken_TakesTheSchemeInAnyCase(t *testing.T) {
	for value, want := range map[string]string{
		"Bearer abc": "abc", "bearer abc": "abc", "BEARER abc": "abc",
		"Basic abc": "", "Bearer": "", "": "", "Bearerabc": "",
	} {
		assert.Equal(t, want, v1alpha1.BearerToken(value), "%q", value)
	}
}
