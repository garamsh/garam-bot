package main

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_WriteThenRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"write", path}, strings.NewReader("a longer first content\n"), &out, &errOut), errOut.String())
	require.Equal(t, 0, run([]string{"write", path}, strings.NewReader("second\n"), &out, &errOut), errOut.String())
	require.Equal(t, 0, run([]string{"read", path}, nil, &out, &errOut), errOut.String())

	assert.Equal(t, "second\n", out.String(), "the second write replaces the first whole")
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file stays behind")
}

func TestRun_WriteKeepsAnExistingMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o755))

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"write", path}, strings.NewReader("new"), &out, &errOut), errOut.String())

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func TestRun_ReadOfAMissingFileExitsFileNotFound(t *testing.T) {
	var out, errOut bytes.Buffer
	assert.Equal(t, exitFileNotFound, run([]string{"read", filepath.Join(t.TempDir(), "absent")}, nil, &out, &errOut))
}

func TestRun_WriteCreatesTheMissingDirectoriesOfItsPath(t *testing.T) {
	root := realDir(t)
	path := filepath.Join(root, "agent", "deep", "token")

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"write", path}, strings.NewReader("x"), &out, &errOut), errOut.String())

	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "x", string(got))
	for _, d := range []string{"agent", filepath.Join("agent", "deep")} {
		info, err := os.Lstat(filepath.Join(root, d))
		require.NoError(t, err)
		assert.Equal(t, os.ModeDir|0o700, info.Mode().Type()|info.Mode().Perm(), "directory %s", d)
	}

	// Control: a second write into the directories now there is taken.
	assert.Equal(t, 0, run([]string{"write", filepath.Join(root, "agent", "deep", "other")}, strings.NewReader("y"), &out, &errOut), errOut.String())
}

func TestRun_WriteBelowAFileExitsFailureAndWritesNothing(t *testing.T) {
	root := realDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "agent"), []byte("a file"), 0o600))

	var out, errOut bytes.Buffer
	assert.Equal(t, exitFailure, run([]string{"write", filepath.Join(root, "agent", "deep", "token")}, strings.NewReader("x"), &out, &errOut))
	got, err := os.ReadFile(filepath.Join(root, "agent"))
	require.NoError(t, err)
	assert.Equal(t, "a file", string(got), "the file in the way is left as it was")
}

func TestRun_UsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"read"}, {"frob", "x"}, {"read", "a", "b"}} {
		var out, errOut bytes.Buffer
		assert.Equal(t, exitFailure, run(args, nil, &out, &errOut), "%v", args)
	}
}

// realDir is a temporary directory by a path that passes through no link, which a write refuses.
func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func TestRun_WriteReplacesALinkAtThePathAndLeavesItsTarget(t *testing.T) {
	dir := realDir(t)
	target, path := filepath.Join(dir, "target"), filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(target, []byte("kept"), 0o600))
	require.NoError(t, os.Symlink(target, path))

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"write", path}, strings.NewReader("token"), &out, &errOut), errOut.String())

	info, err := os.Lstat(path)
	require.NoError(t, err)
	assert.True(t, info.Mode().IsRegular(), "the link is replaced by a file")
	kept, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "kept", string(kept), "the link's target is not written")
}

func TestRun_WriteThroughALinkedDirectoryExitsLink(t *testing.T) {
	dir := realDir(t)
	elsewhere, linked := filepath.Join(dir, "elsewhere"), filepath.Join(dir, "agent")
	require.NoError(t, os.Mkdir(elsewhere, 0o700))
	require.NoError(t, os.Symlink(elsewhere, linked))

	var out, errOut bytes.Buffer
	assert.Equal(t, exitLink, run([]string{"write", filepath.Join(linked, "token")}, strings.NewReader("token"), &out, &errOut))
	entries, err := os.ReadDir(elsewhere)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is written through the link")

	// Control: the same write into the directory itself is taken.
	assert.Equal(t, 0, run([]string{"write", filepath.Join(elsewhere, "token")}, strings.NewReader("token"), &out, &errOut), errOut.String())
}

func TestRun_DialJoinsStdinAndStdoutToALoopbackPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)

	var out, errOut bytes.Buffer
	require.Equal(t, 0, run([]string{"dial", port}, strings.NewReader("ping"), &out, &errOut), errOut.String())

	assert.Equal(t, "ping", out.String(), "the echo's answer reaches stdout once stdin ends")
}

func TestRun_DialToAPortNobodyListensOnExitsFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())

	var out, errOut bytes.Buffer
	assert.Equal(t, exitFailure, run([]string{"dial", port}, strings.NewReader(""), &out, &errOut))
	assert.Equal(t, exitFailure, run([]string{"dial", "0"}, strings.NewReader(""), &out, &errOut), "port 0 is no port")
}

// The filter itself needs a network namespace and is proved by the container provider's suite; what
// is held here is that nothing but a policy and well-formed IPv4 rules reaches it.
func TestRun_BlockAndGuardRefuseWhatIsNoPolicyOrNoWellFormedRule(t *testing.T) {
	for name, args := range map[string][]string{
		"block with nothing":             {"block"},
		"block with no policy":           {"block", "10.0.0.0/8"},
		"guard with nothing":             {"guard"},
		"guard with no policy":           {"guard", "refuse"},
		"refuse a name":                  {"block", "refuse", "10.0.0.0/8", "metadata"},
		"refuse an IPv6":                 {"block", "refuse", "fc00::/7"},
		"refuse with no length":          {"guard", "refuse", "10.0.0.1"},
		"permit with nothing":            {"guard", "permit"},
		"permit with no rule":            {"guard", "permit", "1.1.1.1"},
		"permit a bad resolver":          {"guard", "permit", "nowhere", "10.0.0.0/8/tcp"},
		"permit an IPv6 resolver":        {"guard", "permit", "fc00::1", "10.0.0.0/8/tcp"},
		"permit an IPv6 rule":            {"guard", "permit", "", "fc00::/7/tcp"},
		"permit a rule with no protocol": {"guard", "permit", "", "10.0.0.0/8"},
		"permit a bad protocol":          {"guard", "permit", "", "10.0.0.0/8/icmp"},
		"permit a non-canonical prefix":  {"guard", "permit", "", "10.0.0.1/8/tcp"},
		"permit port 0":                  {"guard", "permit", "", "10.0.0.0/8/tcp/0"},
		"permit a reversed range":        {"guard", "permit", "", "10.0.0.0/8/tcp/9000-8000"},
	} {
		var out, errOut bytes.Buffer

		assert.Equal(t, exitFailure, run(args, nil, &out, &errOut), name)
		assert.Regexp(t, "no policy|no prefix|is not a policy|takes a resolver list|is not an IPv4 prefix|is not an IPv4 address|is not <prefix>|names no canonical IPv4 prefix|names no protocol|is not a port or port range", errOut.String(), name)
	}
}

// permit parses a rule's prefix, protocol and ports.
func TestPermit_ParsesEachRulesPrefixProtocolAndPorts(t *testing.T) {
	resolvers, rules, err := permit([]string{"1.1.1.1,8.8.8.8", "93.184.216.0/24/tcp", "198.51.100.0/24/udp/443,8000-8080"})
	require.NoError(t, err)

	assert.Equal(t, []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")}, resolvers)
	assert.Equal(t, []permitRule{
		{prefix: netip.MustParsePrefix("93.184.216.0/24"), proto: "tcp"},
		{prefix: netip.MustParsePrefix("198.51.100.0/24"), proto: "udp", ports: []portRange{{first: 443, last: 443}, {first: 8000, last: 8080}}},
	}, rules)
}
