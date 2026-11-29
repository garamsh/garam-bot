package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	modelgateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	servingkube "github.com/garamsh/garam-bot/operator/internal/replicaserving/kube"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/gatewayissuer"
	workspacekube "github.com/garamsh/garam-bot/operator/internal/workspaceaccess/kube"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess/proxyissuer"
	"github.com/garamsh/garam-bot/pkg/podworkspace"
)

// workspaceOptions configure interface 7 and the providers it runs (ADR 0099). With namespace empty it
// is off, and every other option must be too.
type workspaceOptions struct {
	namespace         string
	audience          string
	agentImages       stringList
	helperImage       string
	podEnforcesEgress bool
	podModelURL       string
	podToolProxyURL   string
	podEgress         string
	naruModelURL      string
	naruToolProxyURL  string
	naruEgress        string
	maxDials          int
	// gatewayCredentialFile is the Pod place's issuer's credential, podIssueURL the base URL of its
	// gateway's issue surface, and podGatewayTrust the trust ConfigMap that gateway publishes its roots
	// to, as <namespace>/<name> (garam-bot-operator ADR 0100).
	gatewayCredentialFile string
	podIssueURL           string
	podGatewayTrust       string
	// toolCredentialFile is the Pod place's tool issuer's credential, podToolIssueURL the base URL of
	// its tool proxy's issue surface, podToolTrust the trust ConfigMap that proxy publishes its roots to,
	// as <namespace>/<name>, and podToolCatalogs the namespace of the Bots' tool catalogs
	// (garam-bot-operator ADR 0103). apiAudiences are the other audiences the API server accepts.
	toolCredentialFile string
	podToolIssueURL    string
	podToolTrust       string
	podToolCatalogs    string
	apiAudiences       stringList
	// given are the workspace flags the command line sets, --workspace-namespace aside, read by visit.
	given []string
}

// stringList is a flag given once per value.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func (o *workspaceOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.namespace, "workspace-namespace", "",
		"The one namespace every Pod workspace lives in, never a watched one. Empty, interface 7 is off.")
	fs.StringVar(&o.audience, "workspace-audience", workspaceaccess.DefaultAudience,
		"The audience a Bot's projected ServiceAccount token names for interface 7.")
	fs.Var(&o.agentImages, "agent-image",
		"A harness's workspace image, <harness>=<repository>@sha256:<digest>, once per harness.")
	fs.StringVar(&o.helperImage, "workspace-helper-image", "",
		"The Pod provider's file helper image, <repository>@sha256:<digest>.")
	fs.BoolVar(&o.podEnforcesEgress, "pod-workspace-enforces-egress", true,
		"Whether the cluster's network plugin enforces NetworkPolicy egress. "+
			"False, a Pod workspace with egress rules is refused.")
	fs.StringVar(&o.podModelURL, "pod-model-gateway-url", "", "The model gateway a Pod workspace reaches.")
	fs.StringVar(&o.podToolProxyURL, "pod-tool-proxy-url", "", "The tool proxy a Pod workspace reaches.")
	fs.StringVar(&o.podEgress, "pod-workspace-egress", "",
		"Comma-separated egress rules of every Pod workspace, each <cidr>/<protocol>/<port>[-<port>].")
	fs.StringVar(&o.naruModelURL, "naru-model-gateway-url", "", "The model gateway a naru Machine reaches.")
	fs.StringVar(&o.naruToolProxyURL, "naru-tool-proxy-url", "", "The tool proxy a naru Machine reaches.")
	fs.StringVar(&o.naruEgress, "naru-workspace-egress", "",
		"Comma-separated egress rules of every naru Machine, each <cidr>/<protocol>/<port>[-<port>].")
	fs.IntVar(&o.maxDials, "max-dials", workspaceaccess.DefaultMaxDials, "The most dials open in all (DIAL-3).")
	fs.StringVar(&o.gatewayCredentialFile, "model-gateway-credential-file", "",
		"File of the connector's projected ServiceAccount token of the audience garam-model-gateway, with which the "+
			"Pod place's issuer obtains its Bots' model tokens from the chart's gateway. Set with "+
			"--pod-model-gateway-issue-url and --pod-model-gateway-trust-configmap. Empty, no place has an issuer, "+
			"and every session tokens call is answered waiting_for_gateway. A naru place has none either way, as its "+
			"gateway is not the chart's.")
	fs.StringVar(&o.podGatewayTrust, "pod-model-gateway-trust-configmap", "",
		"The ConfigMap, as <namespace>/<name>, the Pod workspaces' model gateway publishes its roots to, under "+
			servingkube.TrustKey+": the gateway is verified against them alone, and they are answered as the model's "+
			"trust. Set with --model-gateway-credential-file.")
	fs.StringVar(&o.podIssueURL, "pod-model-gateway-issue-url", "",
		"The base URL of the Pod workspaces' model gateway's issue surface, apart from "+
			"--pod-model-gateway-url so the workspaces cannot reach it. Set with --model-gateway-credential-file.")
	fs.StringVar(&o.toolCredentialFile, "tool-proxy-credential-file", "",
		"File of the connector's projected ServiceAccount token of the audience "+interface8.Audience+", with which "+
			"the Pod place's tool issuer obtains its Bots' tool tokens from the chart's tool proxy. Set with "+
			"--pod-tool-proxy-issue-url, --pod-tool-proxy-trust-configmap and --pod-tool-catalog-namespace. Empty, "+
			"no place has a tool issuer, and a Bot that declares a tool is answered waiting_for_gateway.")
	fs.StringVar(&o.podToolIssueURL, "pod-tool-proxy-issue-url", "",
		"The base URL of the Pod workspaces' tool proxy's issue surface, apart from --pod-tool-proxy-url so the "+
			"workspaces cannot reach it. Set with --tool-proxy-credential-file.")
	fs.StringVar(&o.podToolTrust, "pod-tool-proxy-trust-configmap", "",
		"The ConfigMap, as <namespace>/<name>, the Pod workspaces' tool proxy publishes its roots to, under "+
			servingkube.TrustKey+": the proxy is verified against them alone, and they are answered as each tool's "+
			"trust. Set with --tool-proxy-credential-file.")
	fs.StringVar(&o.podToolCatalogs, "pod-tool-catalog-namespace", "",
		"The namespace of the Bots' tool catalogs, which name the tools the place holds available for each. Set "+
			"with --tool-proxy-credential-file.")
	fs.Var(&o.apiAudiences, "api-audience",
		"An audience the API server's tokens are accepted for beside the service account issuer its discovery "+
			"answers, once per audience: each other --api-audiences, and each extra --service-account-issuer. A "+
			"federated tool of one is held unavailable (TOK-1).")
}

// visit records the workspace flags fs's command line set, after fs is parsed, so a flag given its
// default value is seen as given too.
func (o *workspaceOptions) visit(fs *flag.FlagSet) {
	workspaceFlags := flag.NewFlagSet("workspaces", flag.ContinueOnError)
	(&workspaceOptions{}).register(workspaceFlags)
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "workspace-namespace" && workspaceFlags.Lookup(f.Name) != nil {
			o.given = append(o.given, "--"+f.Name)
		}
	})
}

// workspaceEnv is what interface 7 is built from beside its options.
type workspaceEnv struct {
	rest       *rest.Config
	kube       kubernetes.Interface
	release    workspaceaccess.Release
	namespaces []string
	keys       workspaceaccess.Keys
	bots       workspaceaccess.Bots
	liveBots   workspaceaccess.LiveBots
	pods       workspaceaccess.Pods
	naru       workspace.Provider
	// service and address are the bot token server's Service and listen address, whose names and port
	// are the origins a proof names.
	service string
	address string
	// botTokenAudience is the audience the bot token server takes, one of the place's own.
	botTokenAudience string
	log              *slog.Logger
}

// workspaceAccess builds interface 7 from o, or answers nil where it is off. A partial configuration
// is refused, so the connector does not start on one.
func workspaceAccess(ctx context.Context, o workspaceOptions, env workspaceEnv) (workspaceaccess.Service, error) {
	if o.namespace == "" {
		if len(o.given) > 0 {
			return nil, fmt.Errorf("%s is set without --workspace-namespace", strings.Join(o.given, ", "))
		}
		return nil, nil
	}
	if slices.Contains(append([]string{env.release.Namespace}, env.namespaces...), o.namespace) {
		return nil, fmt.Errorf("--workspace-namespace %s is the release namespace or a watched one", o.namespace)
	}
	if o.helperImage == "" || o.podModelURL == "" || o.podToolProxyURL == "" {
		return nil, errors.New("with --workspace-namespace, --workspace-helper-image, --pod-model-gateway-url and " +
			"--pod-tool-proxy-url are all required")
	}
	images, err := agentImages(o.agentImages)
	if err != nil {
		return nil, err
	}
	podEgress, err := egressRules(o.podEgress)
	if err != nil {
		return nil, fmt.Errorf("--pod-workspace-egress: %w", err)
	}
	pod, err := podworkspace.New(podworkspace.Config{
		Rest: env.rest, Namespace: o.namespace, HelperImage: o.helperImage, Egress: o.podEnforcesEgress,
	})
	if err != nil {
		return nil, fmt.Errorf("build the Pod provider: %w", err)
	}
	places, err := placesOf(o, env, pod, podEgress)
	if err != nil {
		return nil, err
	}
	origins, err := originsOf(env.service, env.release.Namespace, env.address)
	if err != nil {
		return nil, err
	}
	if err := unmountDefaultToken(ctx, env.kube, o.namespace); err != nil {
		return nil, err
	}
	return workspaceaccess.NewService(workspaceaccess.Config{
		Release: env.release, Namespaces: env.namespaces, Audience: o.audience, Origins: origins,
		PlaceAudiences: placeAudiences(o, env),
		Keys:           env.keys, Pods: env.pods, Bots: env.bots, LiveBots: env.liveBots, Places: places, Images: images,
		MaxDials: o.maxDials, Log: env.log,
	})
}

// placesOf are the places the connector serves workspaces at: the Pod place, and the naru place where
// the naru Machine provider runs. The Pod place's issuer is the chart's model gateway's, verified
// against the roots it publishes, and its tool issuer the chart's tool proxy's, verified so too (ADR
// 0103). The naru place has neither in v1, since a credential of the chart's services' audiences is not
// sent to a service outside it (ADR 0100 decision 7), so its Bots wait for one.
func placesOf(
	o workspaceOptions, env workspaceEnv, pod workspace.Provider, podEgress []workspace.EgressRule,
) (map[string]workspaceaccess.Place, error) {
	podPlace := workspaceaccess.Place{
		Provider: pod, ModelURL: o.podModelURL, ToolProxyURL: o.podToolProxyURL, Egress: podEgress,
	}
	switch {
	case (o.podGatewayTrust == "") != (o.gatewayCredentialFile == "") ||
		(o.podIssueURL == "") != (o.gatewayCredentialFile == ""):
		return nil, errors.New("--model-gateway-credential-file, --pod-model-gateway-issue-url and " +
			"--pod-model-gateway-trust-configmap are set together")
	case o.podGatewayTrust != "":
		namespace, name, ok := strings.Cut(o.podGatewayTrust, "/")
		if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
			return nil, errors.New("--pod-model-gateway-trust-configmap is <namespace>/<name>")
		}
		issuer, err := gatewayissuer.New(gatewayissuer.Config{
			BaseURL: o.podIssueURL, CredentialFile: o.gatewayCredentialFile, Log: env.log,
			Roots: workspacekube.PublishedRoots{Kube: env.kube, Namespace: namespace, Name: name, Key: servingkube.TrustKey},
		})
		if err != nil {
			return nil, fmt.Errorf("the Pod place's issuer: %w", err)
		}
		podPlace.Model = issuer
	case stubModelIssuer != nil:
		podPlace.Model = stubModelIssuer()
	}
	tools, err := toolIssuerOf(o, env)
	if err != nil {
		return nil, err
	}
	if tools != nil {
		podPlace.Tools = tools
	}
	places := map[string]workspaceaccess.Place{"pod": podPlace}
	if env.naru == nil {
		if o.naruModelURL != "" || o.naruToolProxyURL != "" || o.naruEgress != "" {
			return nil, errors.New("a --naru-*-url or --naru-workspace-egress option is set without --naru-url")
		}
		return places, nil
	}
	if o.naruModelURL == "" || o.naruToolProxyURL == "" {
		return nil, errors.New("with the naru Machine provider, --naru-model-gateway-url and " +
			"--naru-tool-proxy-url are required")
	}
	naruEgress, err := egressRules(o.naruEgress)
	if err != nil {
		return nil, fmt.Errorf("--naru-workspace-egress: %w", err)
	}
	places["naru"] = workspaceaccess.Place{
		Provider: env.naru, ModelURL: o.naruModelURL, ToolProxyURL: o.naruToolProxyURL, Egress: naruEgress,
	}
	return places, nil
}

// placeAudiences are the audiences the place's other services accept, beside interface 7's own: the bot
// token server's, the model gateway's, the tool proxy's, and the API server's --api-audiences. A
// federated tool of one is held unavailable (TOK-1).
func placeAudiences(o workspaceOptions, env workspaceEnv) []string {
	return append([]string{env.botTokenAudience, modelgateway.Audience, interface8.Audience}, o.apiAudiences...)
}

// toolIssuerOf is the Pod place's tool issuer, over the chart's tool proxy, or nil where it has none.
func toolIssuerOf(o workspaceOptions, env workspaceEnv) (*proxyissuer.Issuer, error) {
	set := []bool{o.toolCredentialFile != "", o.podToolIssueURL != "", o.podToolTrust != "", o.podToolCatalogs != ""}
	if !slices.Contains(set, true) {
		return nil, nil
	}
	if slices.Contains(set, false) {
		return nil, errors.New("--tool-proxy-credential-file, --pod-tool-proxy-issue-url, " +
			"--pod-tool-proxy-trust-configmap and --pod-tool-catalog-namespace are set together")
	}
	namespace, name, ok := strings.Cut(o.podToolTrust, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return nil, errors.New("--pod-tool-proxy-trust-configmap is <namespace>/<name>")
	}
	issuer, err := proxyissuer.New(proxyissuer.Config{
		BaseURL: o.podToolIssueURL, CredentialFile: o.toolCredentialFile, Log: env.log,
		Roots:    workspacekube.PublishedRoots{Kube: env.kube, Namespace: namespace, Name: name, Key: servingkube.TrustKey},
		Catalogs: workspacekube.ToolCatalogs{Kube: env.kube, Namespace: o.podToolCatalogs, Log: env.log},
	})
	if err != nil {
		return nil, fmt.Errorf("the Pod place's tool issuer: %w", err)
	}
	return issuer, nil
}

// The API server budget of interface 7's clients. Its rechecks read every open dial's Pod and
// workspace every 2 seconds, which client-go's default of 5 a second would queue behind; and a read
// stuck on a half-open connection ends at readTimeout rather than holding its caller.
const (
	workspaceQPS   = 50
	workspaceBurst = 100
	readTimeout    = 10 * time.Second
)

// workspaceClients are interface 7's rest config for the providers, whose dials stream and so take no
// request timeout; one whose every request ends at readTimeout, for the sweep's live Bots; and a
// clientset of that one, for the Pods and the workspace namespace's ServiceAccount.
func workspaceClients(base *rest.Config) (*rest.Config, *rest.Config, kubernetes.Interface, error) {
	streaming := rest.CopyConfig(base)
	streaming.QPS, streaming.Burst = workspaceQPS, workspaceBurst
	reads := rest.CopyConfig(streaming)
	reads.Timeout = readTimeout
	kube, err := kubernetes.NewForConfig(reads)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build interface 7's Kubernetes client: %w", err)
	}
	return streaming, reads, kube, nil
}

// unmountBackoff is how unmountDefaultToken waits for the default ServiceAccount, which the
// ServiceAccount controller creates after the Namespace, and through a conflicting update.
var unmountBackoff = wait.Backoff{
	Duration: 100 * time.Millisecond, Factor: 2, Cap: 5 * time.Second, Steps: math.MaxInt32,
}

// unmountDefaultToken sets automountServiceAccountToken false on the workspace namespace's default
// ServiceAccount, before any workspace is served (ADR 0099 decision 4). It waits, until ctx ends,
// while that ServiceAccount is not made yet or another update conflicts with its own.
func unmountDefaultToken(ctx context.Context, kube kubernetes.Interface, namespace string) error {
	accounts := kube.CoreV1().ServiceAccounts(namespace)
	var last error
	err := wait.ExponentialBackoffWithContext(ctx, unmountBackoff, func(ctx context.Context) (bool, error) {
		account, err := accounts.Get(ctx, "default", metav1.GetOptions{})
		if err == nil {
			if account.AutomountServiceAccountToken != nil && !*account.AutomountServiceAccountToken {
				return true, nil
			}
			off := false
			account.AutomountServiceAccountToken = &off
			_, err = accounts.Update(ctx, account, metav1.UpdateOptions{})
		}
		switch {
		case err == nil:
			return true, nil
		case apierrors.IsNotFound(err), apierrors.IsConflict(err):
			last = err
			return false, nil
		}
		return false, err
	})
	if err != nil {
		if last != nil && ctx.Err() != nil {
			err = last
		}
		return fmt.Errorf("stop the default ServiceAccount of %s mounting its token: %w", namespace, err)
	}
	return nil
}

// agentImages reads --agent-image: each harness once, each image by digest.
func agentImages(values []string) (map[string]string, error) {
	images := make(map[string]string, len(values))
	for _, value := range values {
		harness, image, ok := strings.Cut(value, "=")
		_, digest, byDigest := strings.Cut(image, "@sha256:")
		if !ok || harness == "" || !byDigest || len(digest) != 64 {
			return nil, fmt.Errorf("--agent-image %q is not <harness>=<repository>@sha256:<digest>", value)
		}
		if _, held := images[harness]; held {
			return nil, fmt.Errorf("--agent-image names the harness %q twice", harness)
		}
		images[harness] = image
	}
	return images, nil
}

// egressRules reads a comma-separated list of <cidr>/<protocol>/<port>[-<port>].
func egressRules(value string) ([]workspace.EgressRule, error) {
	var rules []workspace.EgressRule
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		parts := strings.Split(item, "/")
		if len(parts) != 4 {
			return nil, fmt.Errorf("the rule %q is not <cidr>/<protocol>/<port>", item)
		}
		prefix, err := netip.ParsePrefix(parts[0] + "/" + parts[1])
		if err != nil || prefix != prefix.Masked() {
			return nil, fmt.Errorf("the rule %q names no canonical prefix", item)
		}
		protocol := workspace.Protocol(parts[2])
		if protocol != workspace.ProtocolTCP && protocol != workspace.ProtocolUDP {
			return nil, fmt.Errorf("the rule %q names no protocol of tcp or udp", item)
		}
		first, last, ranged := strings.Cut(parts[3], "-")
		if !ranged {
			last = first
		}
		from, errFirst := strconv.ParseUint(first, 10, 16)
		to, errLast := strconv.ParseUint(last, 10, 16)
		if errFirst != nil || errLast != nil || from == 0 || to < from {
			return nil, fmt.Errorf("the rule %q names no port or port range", item)
		}
		rules = append(rules, workspace.EgressRule{
			Prefix: prefix, Protocol: protocol, Ports: []workspace.PortRange{{First: uint16(from), Last: uint16(to)}},
		})
	}
	return rules, nil
}

// originsOf are the https origins a process reaches the server at: the Service's names, at the port
// the server listens on.
func originsOf(service, namespace, address string) ([]string, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil || port == "" {
		return nil, fmt.Errorf("--bot-token-address %q names no port", address)
	}
	var origins []string
	for _, name := range serviceNames(service, namespace) {
		origins = append(origins, "https://"+net.JoinHostPort(name, port))
		if port == "443" {
			origins = append(origins, "https://"+name)
		}
	}
	return origins, nil
}
