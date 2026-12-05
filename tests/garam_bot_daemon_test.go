//go:build unix

package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// daemonPlace is what the test reads of interface 12's place.
type daemonPlace struct {
	Host struct {
		State    string `json:"state"`
		Instance string `json:"instance"`
	} `json:"host"`
}

// TestGaramBotDaemon_RunsItsBotsInOneHostChild runs the built daemon: a Bot declared in a file and a
// Bot applied through the API each run in its host child, the child is started again where it dies,
// and SIGTERM stops both.
func TestGaramBotDaemon_RunsItsBotsInOneHostChild(t *testing.T) {
	binary := buildGaramBotBinary(t)
	// A socket's path is bounded near 100 bytes, which a directory named after the test passes.
	directory, err := os.MkdirTemp("", "gbd")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(directory)) })
	declarations, host := filepath.Join(directory, "declarations"), filepath.Join(directory, "host")
	socket := filepath.Join(directory, "api.sock")
	require.NoError(t, os.Mkdir(declarations, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(declarations, "mira.yaml"),
		[]byte(strings.Replace(garamBotMira, "game-team", "default", 1)), 0o600))

	var output bytes.Buffer
	daemon := exec.Command(binary, "daemon", "--api-socket", socket, "--state-dir", filepath.Join(directory, "state"),
		"--declarations-dir", declarations, "--bindings-dir", filepath.Join(directory, "bindings"), "--host-dir", host)
	daemon.Stdout, daemon.Stderr = &output, &output
	// A host child left behind holds the output open.
	daemon.WaitDelay = 5 * time.Second
	require.NoError(t, daemon.Start())
	exited := make(chan error, 1)
	go func() { exited <- daemon.Wait() }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = daemon.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Log(output.String())
		}
	})

	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	call := func(method, path, body string, into any) (int, error) {
		request, err := http.NewRequest(method, "http://localhost/daemon/v1alpha1"+path, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		response, err := client.Do(request)
		if err != nil {
			return 0, err
		}
		defer func() { _ = response.Body.Close() }()
		data, err := io.ReadAll(response.Body)
		if err != nil || into == nil {
			return response.StatusCode, err
		}
		return response.StatusCode, json.Unmarshal(data, into)
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		status, err := call(http.MethodPut, "/objects/Bot/ada",
			`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":"ada"},"spec":{"persona":{"role":"Writer"},"agent":{"harness":"claude-code"}}}`, nil)
		assert.NoError(c, err)
		assert.Equal(c, http.StatusCreated, status)
	}, 10*time.Second, 50*time.Millisecond)

	// A Bot with no workspace is hosted and says so: the reason is the host child's report, where
	// the daemon alone would write Starting.
	reported := func(c *assert.CollectT) {
		for _, name := range []string{"mira", "ada"} {
			var entry struct {
				Object struct {
					Status struct {
						Conditions []struct {
							Type   string `json:"type"`
							Reason string `json:"reason"`
						} `json:"conditions"`
					} `json:"status"`
				} `json:"object"`
			}
			_, err := call(http.MethodGet, "/objects/Bot/"+name, "", &entry)
			if assert.NoError(c, err) && assert.Len(c, entry.Object.Status.Conditions, 1, name) {
				assert.Equal(c, "NoWorkspace", entry.Object.Status.Conditions[0].Reason, name)
			}
		}
	}
	require.EventuallyWithT(t, reported, 20*time.Second, 100*time.Millisecond)
	var first daemonPlace
	_, err = call(http.MethodGet, "/place", "", &first)
	require.NoError(t, err)
	require.Equal(t, "running", first.Host.State)

	child := hostChildPID(t, daemon.Process.Pid)
	require.NoError(t, syscall.Kill(child, syscall.SIGKILL))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var next daemonPlace
		_, err := call(http.MethodGet, "/place", "", &next)
		assert.NoError(c, err)
		assert.Equal(c, "running", next.Host.State)
		assert.NotEqual(c, first.Host.Instance, next.Host.Instance)
	}, 20*time.Second, 100*time.Millisecond)
	require.EventuallyWithT(t, reported, 20*time.Second, 100*time.Millisecond)

	child = hostChildPID(t, daemon.Process.Pid)
	require.NoError(t, daemon.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-exited:
		stopped = true
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not stop")
	}
	assert.ErrorIs(t, syscall.Kill(child, 0), syscall.ESRCH, "the host child ends before the daemon does")
	status, err := os.ReadFile(filepath.Join(host, "status.json"))
	require.NoError(t, err)
	assert.Contains(t, string(status), `"state":"Stopped"`, "the host child was stopped, not killed")
}

// hostChildPID is the one child process of parent.
func hostChildPID(t *testing.T, parent int) int {
	t.Helper()
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(parent)).Output()
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	require.NoError(t, err)
	return pid
}
