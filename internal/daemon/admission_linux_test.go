package daemon_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// admissionPlace is a socket and an admission directory, neither admitting anyone yet.
type admissionPlace struct {
	socket, dir string
	admission   *daemon.Admission
	listener    *net.UnixListener
}

func newAdmissionPlace(t *testing.T, group int) admissionPlace {
	t.Helper()
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	require.NoError(t, os.Mkdir(etc, 0o755))
	require.NoError(t, os.Chmod(etc, 0o755))
	p := admissionPlace{socket: filepath.Join(root, "run", "api.sock"), dir: filepath.Join(etc, "admit.d")}
	listener, err := v1alpha1.Listen(p.socket, group)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	p.listener = listener
	p.admission = daemon.NewAdmission(daemon.AdmissionOptions{
		Dir: p.dir, Socket: p.socket, SocketGroup: group >= 0, Logger: slog.New(slog.DiscardHandler),
	})
	p.admission.Refresh()
	return p
}

// namedUsers are the uids path's ACL names, with each one's permission.
func namedUsers(t *testing.T, path string) map[int]int {
	t.Helper()
	users := map[int]int{}
	buf := make([]byte, 8192)
	n, err := unix.Getxattr(path, "system.posix_acl_access", buf)
	if errors.Is(err, unix.ENODATA) {
		return users
	}
	require.NoError(t, err)
	for e := buf[4:n]; len(e) >= 8; e = e[8:] {
		if binary.LittleEndian.Uint16(e) == 0x02 {
			users[int(binary.LittleEndian.Uint32(e[4:]))] = int(binary.LittleEndian.Uint16(e[2:]))
		}
	}
	return users
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func TestAdmissionSharesTheSocketByACLAndTakesItBack(t *testing.T) {
	p := newAdmissionPlace(t, -1)
	runtimeDir := filepath.Dir(p.socket)

	require.NoError(t, daemon.Admit(p.dir, 4242))
	require.NoError(t, daemon.Admit(p.dir, 4243))
	p.admission.Refresh()

	assert.Equal(t, []int{4242, 4243}, p.admission.UIDs())
	assert.Equal(t, map[int]int{4242: 1, 4243: 1}, namedUsers(t, runtimeDir), "search alone on the directory")
	assert.Equal(t, map[int]int{4242: 6, 4243: 6}, namedUsers(t, p.socket), "read and write on the socket")

	require.NoError(t, daemon.Revoke(p.dir, 4242))
	p.admission.Refresh()

	assert.Equal(t, []int{4243}, p.admission.UIDs())
	assert.Equal(t, map[int]int{4243: 1}, namedUsers(t, runtimeDir))
	assert.Equal(t, map[int]int{4243: 6}, namedUsers(t, p.socket))

	require.NoError(t, daemon.Revoke(p.dir, 4243))
	require.NoError(t, daemon.Revoke(p.dir, 4243), "revoking twice is no failure")
	p.admission.Refresh()

	assert.Empty(t, p.admission.UIDs())
	assert.Empty(t, namedUsers(t, runtimeDir))
	assert.Empty(t, namedUsers(t, p.socket))
	assert.Equal(t, os.FileMode(0o700), mode(t, runtimeDir), "T-3's modes are what is left")
	assert.Equal(t, os.FileMode(0o600), mode(t, p.socket))
}

// A client that was running before it was admitted connects with no restart of either side, and is
// refused again once revoked.
func TestARunningDaemonAdmitsAndRevokesARunningClient(t *testing.T) {
	f := newFixture(t)
	p := newAdmissionPlace(t, -1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go p.admission.Run(ctx)
	go func() {
		done <- daemon.Serve(ctx, p.listener, daemon.NewHandler(f.start(t), p.admission.UIDs, nil, f.opts.Logger))
	}()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p.socket)
		},
	}}
	status := func() int {
		response, err := client.Get("http://localhost" + v1alpha1.VersionsPath)
		if err != nil {
			return 0
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response.StatusCode
	}
	becomes := func(want int) {
		assert.Eventually(t, func() bool { return status() == want }, 10*time.Second, 50*time.Millisecond, "status %d", want)
	}

	assert.Equal(t, http.StatusForbidden, status(), "not admitted yet")
	require.NoError(t, daemon.Admit(p.dir, os.Geteuid()))
	becomes(http.StatusOK)
	require.NoError(t, daemon.Revoke(p.dir, os.Geteuid()))
	becomes(http.StatusForbidden)
}

func TestAdmissionTakesNobodyFromADirectoryOthersMayWrite(t *testing.T) {
	p := newAdmissionPlace(t, -1)
	require.NoError(t, daemon.Admit(p.dir, 4242))
	p.admission.Refresh()
	require.Equal(t, []int{4242}, p.admission.UIDs(), "the control: the same file admits")

	require.NoError(t, os.Chmod(p.dir, 0o777))
	p.admission.Refresh()

	assert.Empty(t, p.admission.UIDs())
	assert.Empty(t, namedUsers(t, p.socket))
}

func TestAdmissionReadsOnlyFilesNamedByAUID(t *testing.T) {
	p := newAdmissionPlace(t, -1)
	require.NoError(t, daemon.Admit(p.dir, 4242))
	for _, name := range []string{".4243", "04244", "alice", "-1", strconv.FormatUint(1<<32-1, 10)} {
		require.NoError(t, os.WriteFile(filepath.Join(p.dir, name), nil, 0o644))
	}
	require.NoError(t, os.Mkdir(filepath.Join(p.dir, "4245"), 0o755))

	p.admission.Refresh()

	assert.Equal(t, []int{4242}, p.admission.UIDs())
}

// The directory and its parent each have to be a directory only the daemon's account or root may
// change. The owner is not covered: a test cannot give a directory away.
func TestAdmissionTakesNobodyThroughALinkOrAParentOthersMayWrite(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, dir string){
		"the parent is writable by others": func(t *testing.T, dir string) {
			require.NoError(t, os.Chmod(filepath.Dir(dir), 0o777))
		},
		"the directory is a link": func(t *testing.T, dir string) {
			require.NoError(t, os.Rename(dir, dir+".real"))
			require.NoError(t, os.Symlink(dir+".real", dir))
		},
		"the parent is a link": func(t *testing.T, dir string) {
			parent := filepath.Dir(dir)
			require.NoError(t, os.Rename(parent, parent+".real"))
			require.NoError(t, os.Symlink(parent+".real", parent))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newAdmissionPlace(t, -1)
			require.NoError(t, daemon.Admit(p.dir, 4242))
			p.admission.Refresh()
			require.Equal(t, []int{4242}, p.admission.UIDs(), "the control")

			spoil(t, p.dir)
			p.admission.Refresh()

			assert.Empty(t, p.admission.UIDs())
		})
	}
}

// Past the bound the lowest uids are admitted, their ACL is written and the log says so.
func TestAdmissionBoundsTheNumberOfPeople(t *testing.T) {
	p := newAdmissionPlace(t, -1)
	var log bytes.Buffer
	p.admission = daemon.NewAdmission(daemon.AdmissionOptions{
		Dir: p.dir, Socket: p.socket, Logger: slog.New(slog.NewTextHandler(&log, nil)),
	})
	for uid := 1000; uid <= 1500; uid++ {
		require.NoError(t, daemon.Admit(p.dir, uid))
	}

	p.admission.Refresh()

	admitted := p.admission.UIDs()
	require.Len(t, admitted, 500)
	assert.Equal(t, 1499, admitted[499])
	assert.Contains(t, log.String(), "500 are admitted at most: 1500 and above are not")
}

// A directory left with an ACL by an earlier start is one T-3's check refuses until it is taken
// back.
func TestAnEarlierStartsACLDoesNotRefuseTheNextStart(t *testing.T) {
	p := newAdmissionPlace(t, -1)
	require.NoError(t, daemon.Admit(p.dir, 4242))
	p.admission.Refresh()
	require.NoError(t, p.listener.Close())
	_, err := v1alpha1.Listen(p.socket, -1)
	require.ErrorContains(t, err, "T-3", "the control: the ACL's mask reads as the group's permission")

	require.NoError(t, daemon.UnshareSocketDir(p.socket, false))
	listener, err := v1alpha1.Listen(p.socket, -1)

	require.NoError(t, err)
	require.NoError(t, listener.Close())
}
