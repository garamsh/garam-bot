//go:build e2e

package connector

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// environment is what the suite owns: a kind cluster, the registry its nodes pull from, and the two
// stand-ins beside it. Everything is named after the cluster, so a run removes only what it made.
type environment struct {
	root, operatorDir, dist string
	cluster, kubeconfig     string
	kindBin, helmBin        string

	registry, registryPort string
	// images are the chart's image references, by role, each <registry>/<name>:e2e@sha256:<pushed digest>.
	images map[string]string

	refIP, gwIP, nodeIP string
	// grn is the cluster record the registration token was minted for.
	grn string
}

func newEnvironment() (*environment, error) {
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil, fmt.Errorf("find the repository: %w", err)
	}
	e := &environment{root: strings.TrimSpace(string(top)), images: map[string]string{}}
	e.operatorDir = filepath.Join(e.root, "operator")
	e.dist = filepath.Join(e.operatorDir, "dist", "connector-e2e")
	if err := os.MkdirAll(e.dist, 0o750); err != nil {
		return nil, err
	}
	e.cluster = os.Getenv("E2E_CLUSTER")
	if e.cluster == "" {
		e.cluster = "gb-conn-" + strings.ToLower(rand.Text()[:5])
	}
	e.kubeconfig = filepath.Join(e.dist, "kubeconfig-"+e.cluster)
	e.kindBin = filepath.Join(e.operatorDir, "bin", "kind")
	e.helmBin = filepath.Join(e.operatorDir, "bin", "helm")
	e.registry = e.cluster + "-registry"
	return e, nil
}

func (e *environment) refName() string { return e.cluster + "-ref" }
func (e *environment) gwName() string  { return e.cluster + "-gateway" }
func (e *environment) node() string    { return e.cluster + "-control-plane" }

// sh runs a command in dir with extra environment, writes what it printed to the spec's log, and answers it.
func sh(dir string, extraEnv []string, stdin string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	_, _ = fmt.Fprintf(GinkgoWriter, "$ %s %s\n", name, strings.Join(args, " "))
	err := cmd.Run()
	_, _ = fmt.Fprint(GinkgoWriter, out.String())
	if err != nil {
		return out.String(), fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out.String())
	}
	return out.String(), nil
}

func (e *environment) docker(args ...string) string {
	GinkgoHelper()
	out, err := sh(e.root, nil, "", "docker", args...)
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(out)
}

// kubectl runs kubectl against the suite's cluster alone.
func (e *environment) kubectl(args ...string) (string, error) {
	return sh(e.operatorDir, []string{"KUBECONFIG=" + e.kubeconfig}, "", "kubectl", args...)
}

func (e *environment) kubectlIn(stdin string, args ...string) (string, error) {
	return sh(e.operatorDir, []string{"KUBECONFIG=" + e.kubeconfig}, stdin, "kubectl", args...)
}

func (e *environment) mustKubectl(args ...string) string {
	GinkgoHelper()
	out, err := e.kubectl(args...)
	Expect(err).NotTo(HaveOccurred())
	return out
}

// buildImages builds every image the chart runs, from the working tree. The connector is built with the
// e2e tag, which adds the stub model issuer no release carries.
func (e *environment) buildImages() {
	By("building the images")
	build := func(name, dockerfile, context string, extra ...string) {
		args := append([]string{"build", "-q", "-f", dockerfile, "-t", e.local(name)}, extra...)
		e.docker(append(args, context)...)
	}
	build("manager", filepath.Join(e.operatorDir, "Dockerfile"), e.operatorDir)
	build("connector", filepath.Join(e.operatorDir, "build", "connector.Dockerfile"), e.operatorDir,
		"--build-arg", "GOTAGS=e2e")
	build("peers", filepath.Join(e.operatorDir, "test", "e2e", "connector", "peers.Dockerfile"), e.operatorDir)
	build("runtime", filepath.Join(e.root, "build", "runtime.Dockerfile"), e.root)
	build("workspacefile", filepath.Join(e.root, "build", "workspacefile.Dockerfile"), e.root)
	build(harness, filepath.Join(e.root, "build", "claude-code.Dockerfile"), e.root)
}

// local is the name an image is built under, before it is pushed.
func (e *environment) local(name string) string { return e.cluster + "/" + name + ":e2e" }

func (e *environment) startRegistry() {
	By("starting the registry the kind nodes pull from")
	e.docker("run", "-d", "--name", e.registry, "-p", "127.0.0.1:0:5000", "registry:2")
	e.readRegistryPort()
}

// readRegistryPort reads the host port the registry is published on. Docker publishes it again when the
// container joins the kind network, and may choose another port, so it is read after that too.
func (e *environment) readRegistryPort() {
	port := e.docker("port", e.registry, "5000/tcp")
	e.registryPort = port[strings.LastIndex(port, ":")+1:]
}

func (e *environment) startCluster() {
	By("creating the kind cluster " + e.cluster)
	_, err := sh(e.operatorDir, nil, "", e.kindBin, "create", "cluster",
		"--name", e.cluster, "--kubeconfig", e.kubeconfig, "--wait", "180s")
	Expect(err).NotTo(HaveOccurred())
	e.docker("network", "connect", "kind", e.registry)
	e.readRegistryPort()
	e.nodeIP = e.containerIP(e.node())
	// The kubelet pulls an image by digest and always, so the nodes pull from the registry beside them.
	host := "127.0.0.1:" + e.registryPort
	e.docker("exec", e.node(), "mkdir", "-p", "/etc/containerd/certs.d/"+host)
	_, err = sh(e.root, nil, fmt.Sprintf("server = \"http://%s:5000\"\n", e.registry), "docker", "exec", "-i", e.node(),
		"tee", "/etc/containerd/certs.d/"+host+"/hosts.toml")
	Expect(err).NotTo(HaveOccurred())
}

func (e *environment) containerIP(name string) string {
	GinkgoHelper()
	ip := e.docker("inspect", "-f", `{{(index .NetworkSettings.Networks "kind").IPAddress}}`, name)
	Expect(ip).NotTo(BeEmpty())
	return ip
}

// pushImages pushes the images and takes the digest the registry reports, which the chart pins.
func (e *environment) pushImages() {
	By("pushing the images")
	for _, name := range []string{"manager", "connector", "runtime", "workspacefile", harness} {
		remote := "127.0.0.1:" + e.registryPort + "/" + name + ":e2e"
		e.docker("tag", e.local(name), remote)
		e.docker("push", "-q", remote)
		repoDigest := e.docker("inspect", "-f", "{{index .RepoDigests 0}}", remote)
		e.images[name] = remote + repoDigest[strings.Index(repoDigest, "@"):]
	}
}

// startPeers runs the reference server and the stub gateway on the kind network. A node cannot reach a
// process on the host, but it reaches a container there as it reaches the registry.
func (e *environment) startPeers() {
	By("starting the reference server and the stub gateway")
	// Port 443, which is where the chart's egress to garam reaches it; its certificate names the
	// container's own address, which the connector dials.
	e.docker("run", "-d", "--name", e.refName(), "--network", "kind", e.local("peers"), "sh", "-c",
		`mkdir -p /data && exec cluster-connection-reference --dir /data serve --listen 0.0.0.0:443 `+
			`--host "$(hostname -i | cut -d' ' -f1)"`)
	e.docker("run", "-d", "--name", e.gwName(), "--network", "kind", e.local("peers"), "stubgateway", ":8080")
	e.refIP, e.gwIP = e.containerIP(e.refName()), e.containerIP(e.gwName())
	Eventually(func() error {
		_, err := sh(e.root, nil, "", "docker", "exec", e.refName(), "test", "-s", "/data/ca.pem")
		return err
	}).WithTimeout(30e9).WithPolling(1e9).Should(Succeed())
	e.docker("cp", e.refName()+":/data/ca.pem", filepath.Join(e.dist, "ca.pem"))
}

// fixture runs one fixture subcommand of the reference server, with stdin where it reads a file.
func (e *environment) fixture(stdin string, args ...string) (string, error) {
	base := make([]string, 0, 6+len(args))
	base = append(base, "exec", "-i", e.refName(), "cluster-connection-reference", "--dir", "/data")
	return sh(e.root, nil, stdin, "docker", append(base, args...)...)
}

// declare has the reference server declare object, a JSON object, to the cluster under id.
func (e *environment) declare(id string, object map[string]any) {
	GinkgoHelper()
	body, err := json.Marshal(map[string]any{"cluster": e.grn, "id": id, "object": object})
	Expect(err).NotTo(HaveOccurred())
	_, err = e.fixture(string(body), "declare", "/dev/stdin")
	Expect(err).NotTo(HaveOccurred())
}

// latestReport is the reference server's latest-report answer for the cluster.
type latestReport struct {
	LastContactAt *string `json:"lastContactAt"`
	Report        *struct {
		Declarations []struct {
			ID      string `json:"id"`
			Outcome string `json:"outcome"`
			Message string `json:"message"`
		} `json:"declarations"`
		Objects []struct {
			Kind      string         `json:"kind"`
			Namespace string         `json:"namespace"`
			Name      string         `json:"name"`
			Owner     string         `json:"owner"`
			Spec      map[string]any `json:"spec"`
		} `json:"objects"`
	} `json:"report"`
}

func (e *environment) latestReport() (latestReport, string, error) {
	out, err := e.fixture("", "latest-report", e.grn)
	var report latestReport
	if err != nil {
		return report, out, err
	}
	return report, out, json.Unmarshal([]byte(out), &report)
}

// installChart registers nothing itself: it gives the connector the reference server's root and a
// registration token, and installs the chart, which the connector then registers with.
func (e *environment) installChart() {
	By("installing the chart")
	for _, ns := range []string{releaseNS, botsNS} {
		e.mustKubectl("create", "namespace", ns)
	}
	e.mustKubectl("-n", releaseNS, "create", "configmap", "garam-root",
		"--from-file=ca.crt="+filepath.Join(e.dist, "ca.pem"))
	out, err := e.fixture("", "mint-token")
	Expect(err).NotTo(HaveOccurred())
	var minted struct {
		RegistrationToken string `json:"registrationToken"`
		Cluster           string `json:"cluster"`
	}
	Expect(json.Unmarshal([]byte(out), &minted)).To(Succeed())
	e.grn = minted.Cluster
	e.mustKubectl("-n", releaseNS, "create", "secret", "generic", "garam-connector-registration",
		"--from-literal=token="+minted.RegistrationToken)

	values := filepath.Join(e.dist, "values.yaml")
	Expect(os.WriteFile(values, []byte(e.values()), 0o600)).To(Succeed())
	_, err = sh(e.operatorDir, []string{"KUBECONFIG=" + e.kubeconfig}, "", e.helmBin, "install", releaseName,
		filepath.Join("deploy", "charts", "garam-connector"), "-n", releaseNS, "-f", values, "--wait", "--timeout", "5m")
	Expect(err).NotTo(HaveOccurred())
}

func (e *environment) values() string {
	return fmt.Sprintf(`watchNamespaces: [%[1]s]
images:
  manager: %[2]s
  connector: %[3]s
  runtime: %[4]s
  workspaceHelper: %[5]s
  agents:
    claude-code: %[6]s
apiServer:
  cidr: %[7]s/32
  port: 6443
connector:
  garamURL: https://%[8]s
  garamRoot:
    configMap: garam-root
  garamEgressCIDR: %[8]s/32
workspaces:
  namespace: %[9]s
  pod:
    modelGatewayURL: http://%[10]s:8080
    toolProxyURL: http://%[10]s:8080
    egress:
      - {cidr: %[10]s/32, protocol: tcp, port: 8080}
      - {cidr: 0.0.0.0/0, protocol: udp, port: 53}
      - {cidr: 0.0.0.0/0, protocol: tcp, port: 53}
`, botsNS, e.images["manager"], e.images["connector"], e.images["runtime"], e.images["workspacefile"],
		e.images[harness], e.nodeIP, e.refIP, workspacesNS, e.gwIP)
}

// teardown removes the cluster and the containers this run made. It ignores a failure of each, so the
// rest still goes.
func (e *environment) teardown() {
	_, _ = sh(e.operatorDir, nil, "", e.kindBin, "delete", "cluster", "--name", e.cluster, "--kubeconfig", e.kubeconfig)
	for _, c := range []string{e.refName(), e.gwName(), e.registry} {
		_, _ = sh(e.root, nil, "", "docker", "rm", "-f", c)
	}
	for _, name := range []string{"manager", "connector", "peers", "runtime", "workspacefile", harness} {
		_, _ = sh(e.root, nil, "", "docker", "rmi", "-f", e.local(name), "127.0.0.1:"+e.registryPort+"/"+name+":e2e")
	}
	_ = os.Remove(e.kubeconfig)
}
