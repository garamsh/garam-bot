//go:build chart

package chart

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"testing"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestChart_ShipsInterfaceOnesCRDs(t *testing.T) {
	want := map[string][]byte{}
	if err := fs.WalkDir(botv1.CRDs, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(botv1.CRDs, name)
		want[path.Base(name)] = data
		return err
	}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(chartDir, "crds", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(want) {
		t.Errorf("crds/ holds %d files, want interface 1's %d", len(files), len(want))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, want[filepath.Base(file)]) {
			t.Errorf("crds/%s is not interface 1's; run `make chart-crds`", filepath.Base(file))
		}
	}
}

func TestChart_Install(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Connector chart install")
}

// The chart installed into an envtest API server with no CRDs, whose namespaces enforce PodSecurity
// restricted: once with --skip-crds, then a second release watching a namespace the first claimed,
// then a release claiming a namespace of its own, then one with a workspace namespace and another
// naming the same one.
// fourthNamespace is the release namespace of the release with a workspace namespace, the model
// gateway and the tool proxy.
const fourthNamespace = "fourth-system"

var _ = Describe("The connector chart installed into an API server", Ordered, func() {
	var (
		ctx        = context.Background()
		k8sClient  client.Client
		kubeconfig string
	)

	install := func(name, namespace string, args ...string) (string, error) {
		cmd := exec.Command(helm, append([]string{
			"install", name, chartDir, "--namespace", namespace, "--values", fullValues, "--kubeconfig", kubeconfig,
		}, args...)...)
		cmd.Env = append(os.Environ(), "HELM_CACHE_HOME="+GinkgoT().TempDir(),
			"HELM_CONFIG_HOME="+GinkgoT().TempDir(), "HELM_DATA_HOME="+GinkgoT().TempDir())
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	crdInstalled := func() bool {
		err := k8sClient.Get(ctx, client.ObjectKey{Name: "bots.bot.garam.sh"}, &apiextensionsv1.CustomResourceDefinition{})
		if !apierrors.IsNotFound(err) {
			Expect(err).NotTo(HaveOccurred())
		}
		return err == nil
	}

	BeforeAll(func() {
		environment := &envtest.Environment{}
		config, err := environment.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(environment.Stop)

		scheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(scheme)).To(Succeed())
		Expect(apiextensionsv1.AddToScheme(scheme)).To(Succeed())
		k8sClient, err = client.New(config, client.Options{Scheme: scheme})
		Expect(err).NotTo(HaveOccurred())

		user, err := environment.AddUser(envtest.User{Name: "chart-check", Groups: []string{"system:masters"}}, nil)
		Expect(err).NotTo(HaveOccurred())
		data, err := user.KubeConfig()
		Expect(err).NotTo(HaveOccurred())
		kubeconfig = filepath.Join(GinkgoT().TempDir(), "kubeconfig")
		Expect(os.WriteFile(kubeconfig, data, 0o600)).To(Succeed())

		namespaces := []string{
			releaseNamespace, "second-system", "third-system", "third-team", fourthNamespace, "fourth-team",
			"fifth-system", "fifth-team", watched[0], watched[1],
		}
		for _, name := range namespaces {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{
				Name:   name,
				Labels: map[string]string{"pod-security.kubernetes.io/enforce": "restricted"}})).To(Succeed())
		}
	})

	It("installs with --skip-crds and leaves interface 1's CRDs out", func() {
		out, err := install(releaseName, releaseNamespace, "--skip-crds")
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(crdInstalled()).To(BeFalse())
	})

	It("refuses a second release watching a namespace the first claimed, and keeps the first's claim", func() {
		out, err := install("second", "second-system", "--set-json", `watchNamespaces=["`+watched[1]+`"]`)
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring(`Lease "%s" in namespace "%s" exists and cannot be imported`, claimName, watched[1]))

		var claim coordinationv1.Lease
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: watched[1], Name: claimName}, &claim)).To(Succeed())
		Expect(claim.Spec.HolderIdentity).To(Equal(ptr.To(releaseNamespace + "/" + releaseName)))
	})

	It("installs a release claiming a namespace of its own, with interface 1's CRDs", func() {
		out, err := install("third", "third-system", "--set-json", `watchNamespaces=["third-team"]`)
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(crdInstalled()).To(BeTrue())
	})

	It("installs a release's workspace namespace, and refuses a second release naming it", func() {
		out, err := install("fourth", fourthNamespace,
			append([]string{"--set-json", `watchNamespaces=["fourth-team"]`}, valueSets["model gateway tool proxy"]...)...)
		Expect(err).NotTo(HaveOccurred(), out)
		var namespace corev1.Namespace
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: workspaceNamespace}, &namespace)).To(Succeed())
		Expect(namespace.Labels).To(HaveKeyWithValue("bot.garam.sh/workspace-release", "fourth-system.fourth"))

		out, err = install("fifth", "fifth-system",
			append([]string{"--set-json", `watchNamespaces=["fifth-team"]`}, workspaceValues...)...)
		Expect(err).To(HaveOccurred())
		Expect(out).To(ContainSubstring(`Namespace "%s" in namespace "" exists and cannot be imported`, workspaceNamespace))
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: workspaceNamespace}, &namespace)).To(Succeed())
		Expect(namespace.Labels).To(HaveKeyWithValue("bot.garam.sh/workspace-release", "fourth-system.fourth"))
	})

	It("runs each program's Pod as a namespace enforcing PodSecurity restricted admits it", func() {
		var deployments, fourth, gateway, proxy appsv1.DeploymentList
		Expect(k8sClient.List(ctx, &deployments, client.InNamespace(releaseNamespace))).To(Succeed())
		Expect(deployments.Items).To(HaveLen(2))
		Expect(k8sClient.List(ctx, &fourth, client.InNamespace(fourthNamespace))).To(Succeed())
		Expect(fourth.Items).To(HaveLen(2), "the manager and the connector")
		Expect(k8sClient.List(ctx, &gateway, client.InNamespace(gatewayNamespace))).To(Succeed())
		Expect(gateway.Items).To(HaveLen(1), "the model gateway, in its own namespace")
		Expect(k8sClient.List(ctx, &proxy, client.InNamespace(proxyNamespace))).To(Succeed())
		Expect(proxy.Items).To(HaveLen(1), "the tool proxy, in its own namespace")
		for _, deployment := range slices.Concat(deployments.Items, fourth.Items, gateway.Items, proxy.Items) {
			pod := &corev1.Pod{
				Name: deployment.Name, Namespace: deployment.Namespace,
				Spec: deployment.Spec.Template.Spec,
			}
			Expect(k8sClient.Create(ctx, pod, client.DryRunAll)).To(Succeed(), deployment.Name)

			// The control: the same Pod without its containers' security contexts is refused, so the
			// namespace enforces restricted.
			control := pod.DeepCopy()
			for i := range control.Spec.Containers {
				control.Spec.Containers[i].SecurityContext = nil
			}
			Expect(k8sClient.Create(ctx, control, client.DryRunAll)).To(
				MatchError(ContainSubstring(`violates PodSecurity "restricted`)), deployment.Name)
		}
	})

	It("keeps the gateway's and the proxy's namespaces, keys, pairs and roots, and the credentials' namespace", func() {
		cmd := exec.Command(helm, "uninstall", "fourth", "--namespace", fourthNamespace, "--kubeconfig", kubeconfig)
		cmd.Env = append(os.Environ(), "HELM_CACHE_HOME="+GinkgoT().TempDir(),
			"HELM_CONFIG_HOME="+GinkgoT().TempDir(), "HELM_DATA_HOME="+GinkgoT().TempDir())
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
		var namespace corev1.Namespace
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: gatewayNamespace}, &namespace)).To(Succeed())
		Expect(namespace.DeletionTimestamp).To(BeNil(), "the gateway's namespace is being deleted")
		for _, name := range []string{gatewaySigningSecret, gatewayServingSecret} {
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: gatewayNamespace, Name: name}, &corev1.Secret{})).
				To(Succeed(), name)
		}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: gatewayNamespace, Name: gatewayTrust}, &corev1.ConfigMap{})).
			To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: proxyNamespace}, &namespace)).To(Succeed())
		Expect(namespace.DeletionTimestamp).To(BeNil(), "the proxy's namespace is being deleted")
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: credentialsNamespace}, &namespace)).To(Succeed())
		Expect(namespace.DeletionTimestamp).To(BeNil(), "the tool credentials' namespace is being deleted")
		for _, name := range []string{proxySigningSecret, proxyServingSecret} {
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: proxyNamespace, Name: name}, &corev1.Secret{})).
				To(Succeed(), name)
		}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: proxyNamespace, Name: proxyTrust}, &corev1.ConfigMap{})).
			To(Succeed())
		// The control: the release's other objects are gone.
		for _, deployment := range []client.ObjectKey{
			{Namespace: gatewayNamespace, Name: "fourth-model-gateway"}, {Namespace: proxyNamespace, Name: "fourth-tool-proxy"},
		} {
			err = k8sClient.Get(ctx, deployment, &appsv1.Deployment{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "the Deployment %s: %v", deployment, err)
		}
	})
})
