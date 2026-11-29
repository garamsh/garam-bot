//go:build e2e

// Package connector is the connector chart's end-to-end suite: a kind cluster installed from the chart
// against the cluster-connection reference server, which stands in for garam, run for #1256's
// criteria (see docs/architecture/connector.md §End-to-end suite). It owns the cluster it creates and
// the containers beside it, and removes them when it ends.
package connector

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	releaseNS    = "garam-system"
	botsNS       = "bots"
	workspacesNS = "garam-workspaces"
	releaseName  = "garam-connector"
	harness      = "claude-code"
	kindBot      = "Bot"
	// maxLoad is the load average above which the suite does not start a cluster.
	maxLoad = 12.0
)

// env is what BeforeSuite built, which the specs read.
var env *environment

func TestConnectorE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	// A heavy run starts only on a quiet machine: kind and the image builds are what the load average
	// and a naru qemu-system process would show the machine is already busy with.
	if err := checkMachine(); err != nil {
		t.Fatalf("refusing to start: %v", err)
	}
	RunSpecs(t, "connector chart end to end", Label("e2e"))
}

var _ = BeforeSuite(func() {
	var err error
	env, err = newEnvironment()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() {
		if os.Getenv("E2E_KEEP") != "" {
			_, _ = fmt.Fprintf(GinkgoWriter, "E2E_KEEP is set: cluster %s and its containers are kept\n", env.cluster)
			return
		}
		env.teardown()
	})
	env.buildImages()
	env.startRegistry()
	env.startCluster()
	env.pushImages()
	env.startPeers()
	env.installChart()
})

// checkMachine refuses a start where the load average is above maxLoad or a naru qemu-system process runs.
func checkMachine() error {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return fmt.Errorf("read the load average: %w", err)
	}
	load, err := strconv.ParseFloat(strings.Fields(string(raw))[0], 64)
	if err != nil {
		return fmt.Errorf("read the load average: %w", err)
	}
	if load > maxLoad {
		return fmt.Errorf("the load average is %.2f, above %.0f", load, maxLoad)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(comm)), "qemu-system") {
			return fmt.Errorf("a qemu-system process runs (pid %s)", e.Name())
		}
	}
	return nil
}

// eventually is Eventually with the suite's polling interval.
func eventually(timeout time.Duration, f any) AsyncAssertion {
	return Eventually(f).WithTimeout(timeout).WithPolling(2 * time.Second)
}
