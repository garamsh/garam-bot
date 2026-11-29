// Command tool-proxy is interface 8's tool proxy at a cluster (garam-bot ADR 0045, operator ADR 0101):
// it issues each bot's tool tokens to the connector, and forwards the bots' tool calls to each tool's
// MCP server with the tool's own credential. It runs apart from the connector and the model gateway, so
// a tool's credential is in no program that holds the cluster's identity or the provider's key, and it
// reads each Bot from the tool Secret the manager writes into the tool credentials' namespace.
package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	botkube "github.com/garamsh/garam-bot/operator/internal/bottoken/kube"
	"github.com/garamsh/garam-bot/operator/internal/issuercredential"
	credentialkube "github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
	"github.com/garamsh/garam-bot/operator/internal/replicaserving"
	servingkube "github.com/garamsh/garam-bot/operator/internal/replicaserving/kube"
	"github.com/garamsh/garam-bot/operator/internal/toolproxy"
	toolkube "github.com/garamsh/garam-bot/operator/internal/toolproxy/kube"
)

type options struct {
	address        string
	issueAddress   string
	service        string
	namespace      string
	credentials    string
	servingSecret  string
	trustConfigMap string
	signingSecret  string
	issuer         string
	own            prefixes
	allowed        prefixes
	botBurst       int
	botEvery       time.Duration
	issuerBurst    int
	issuerEvery    time.Duration
	kubeQPS        float64
	kubeBurst      int
}

// prefixes is a flag of comma-separated CIDRs.
type prefixes []netip.Prefix

func (p *prefixes) String() string {
	names := make([]string, len(*p))
	for i, prefix := range *p {
		names[i] = prefix.String()
	}
	return strings.Join(names, ",")
}

func (p *prefixes) Set(value string) error {
	for raw := range strings.SplitSeq(value, ",") {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return fmt.Errorf("%q is no CIDR", raw)
		}
		*p = append(*p, prefix.Masked())
	}
	return nil
}

func (o *options) register(flags *flag.FlagSet) {
	flags.StringVar(&o.address, "listen-address", ":8443",
		"The address the proxy serves its tool surface on, which the workspaces reach.")
	flags.StringVar(&o.issueAddress, "issue-address", ":8444",
		"The address the proxy serves its issue surface on, apart, so the network admits the connector alone to it (T-2).")
	flags.StringVar(&o.service, "service", "garam-tool-proxy",
		"The Service in --namespace the workspaces and the connector reach the proxy by. The serving certificate names it.")
	flags.StringVar(&o.namespace, "namespace", "",
		"The namespace the proxy runs in, which holds its signing key's and serving Secrets and its trust ConfigMap.")
	flags.StringVar(&o.credentials, "credentials-namespace", "",
		"The namespace of the Bots' tool Secrets, apart from --namespace, which the proxy reads each Bot from by name.")
	flags.StringVar(&o.servingSecret, "serving-secret", "garam-tool-proxy-serving",
		"The Secret in --namespace every replica's serving certificate and key are shared in. The chart creates it empty.")
	flags.StringVar(&o.trustConfigMap, "trust-configmap", "garam-tool-proxy-trust",
		"The ConfigMap in --namespace the serving certificates are published to, under "+servingkube.TrustKey+
			", which the connector answers as each tool's trust. The chart creates it empty.")
	flags.StringVar(&o.signingSecret, "signing-key-secret", "garam-tool-proxy-signing-key",
		"The Secret the proxy writes its signing key to once, and every replica reads it from.")
	flags.StringVar(&o.issuer, "issuer", "",
		"The one ServiceAccount, as <namespace>/<name>, whose projected token of the audience "+interface8.Audience+
			" obtains tool tokens: the connector's.")
	flags.Var(&o.own, "own-ranges",
		"The cluster's own ranges, its Service and Pod CIDRs, comma-separated, which the proxy connects to no address of "+
			"beside the ranges SEC-4 refuses.")
	flags.Var(&o.allowed, "allowed-ranges",
		"CIDRs, comma-separated, the proxy connects to despite SEC-4: a tool the place serves on its own network on purpose.")
	flags.IntVar(&o.botBurst, "bot-burst", 120, "How many tool calls a bot may make at once.")
	flags.DurationVar(&o.botEvery, "bot-every", 500*time.Millisecond, "How long a bot's tool call takes to come back.")
	flags.IntVar(&o.issuerBurst, "issuer-burst", 600, "How many tool tokens the issuer may obtain at once.")
	flags.DurationVar(&o.issuerEvery, "issuer-every", 100*time.Millisecond,
		"How long an issuer's token call takes to come back.")
	// Each call reads its Bot's tool Secret, and each issue the issuer's Pod, so client-go's default of
	// 5 reads a second would queue the calls behind one another.
	flags.Float64Var(&o.kubeQPS, "kube-qps", 50, "How many requests a second the proxy makes of the API server.")
	flags.IntVar(&o.kubeBurst, "kube-burst", 100, "How many requests the proxy makes of the API server at once.")
}

func main() {
	var o options
	o.register(flag.CommandLine)
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("tool proxy stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options, log *slog.Logger) error {
	if err := o.check(); err != nil {
		return err
	}
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return fmt.Errorf("load the cluster's configuration: %w", err)
	}
	kube, err := kubernetes.NewForConfig(o.budgeted(restConfig))
	if err != nil {
		return err
	}
	key, err := servingkube.SigningKeys{Kube: kube, Namespace: o.namespace, Name: o.signingSecret}.Load(ctx)
	if err != nil {
		return fmt.Errorf("load the signing key: %w", err)
	}
	serving, err := replicaserving.NewServing(replicaserving.ServingConfig{
		Store: servingkube.ServingSecret{Kube: kube, Namespace: o.namespace, Name: o.servingSecret},
		Trust: servingkube.TrustConfigMap{
			Kube: kube, Namespace: o.namespace, Name: o.trustConfigMap, Key: servingkube.TrustKey,
		},
		Name: "garam-tool-proxy", DNSNames: serviceNames(o.service, o.namespace), Log: log,
	})
	if err != nil {
		return err
	}
	if err := serving.Load(ctx); err != nil {
		return fmt.Errorf("load the serving certificate: %w", err)
	}
	go serving.Run(ctx)
	listener, err := net.Listen("tcp", o.address)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	issueListener, err := net.Listen("tcp", o.issueAddress)
	if err != nil {
		return fmt.Errorf("listen for the issue surface: %w", err)
	}
	built, err := build(o, deps{
		kube: kube, signingKey: key, serving: serving, listener: listener, issueListener: issueListener, log: log,
	})
	if err != nil {
		return err
	}
	return built.serve(ctx)
}

// deps are what build assembles the proxy over: the cluster, the signing key and serving pair every
// replica shares, and a listener for each surface.
type deps struct {
	kube                    kubernetes.Interface
	signingKey              *ecdsa.PrivateKey
	serving                 pair
	listener, issueListener net.Listener
	log                     *slog.Logger
}

// pair is the serving pair every replica shares, as replicaserving.Serving holds it.
type pair interface {
	toolproxy.Serving
	GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
}

// assembled is the proxy as build assembles it: the config pkg/toolproxy is given, and serve, which
// serves each surface on its own listener until ctx ends.
type assembled struct {
	config proxy.Config
	serve  func(ctx context.Context) error
}

// build assembles the proxy under o over d: its Bots from the tool credentials' namespace, its issuer
// the one ServiceAccount o names, whose Pods are taken as that account's alone, and each surface
// answered 503 while the serving pair is not yet trusted (T-3).
func build(o options, d deps) (assembled, error) {
	_, account, _ := strings.Cut(o.issuer, "/")
	config := proxy.Config{
		Place:  toolkube.ToolSecrets{Kube: d.kube, Namespace: o.credentials, Log: d.log},
		Keys:   toolproxy.Keys{APIServer: apiServerKeys{botkube.Keys{Kube: d.kube}}},
		Pods:   toolproxy.Pods{Pods: credentialkube.Pods{Kube: d.kube}, ServiceAccount: account},
		Issuer: issuerSubject(o.issuer), SigningKey: d.signingKey, Own: o.own, Allowed: o.allowed,
		BotBurst: o.botBurst, BotEvery: o.botEvery, IssuerBurst: o.issuerBurst, IssuerEvery: o.issuerEvery, Log: d.log,
	}
	served, err := proxy.New(config)
	if err != nil {
		return assembled{}, err
	}
	tools := toolproxy.WhileTrusted(d.serving, served.ToolSurface())
	issues := toolproxy.WhileTrusted(d.serving, served.IssueSurface())
	return assembled{config: config, serve: func(ctx context.Context) error {
		return serve(ctx, d.listener, d.issueListener, tools, issues, d.serving.GetCertificate, d.log)
	}}, nil
}

// budgeted is a copy of cfg under the proxy's API server budget, --kube-qps and --kube-burst.
func (o options) budgeted(cfg *rest.Config) *rest.Config {
	budgeted := rest.CopyConfig(cfg)
	budgeted.QPS, budgeted.Burst = float32(o.kubeQPS), o.kubeBurst
	return budgeted
}

// check refuses options the proxy cannot serve under.
func (o options) check() error {
	switch {
	case o.namespace == "" || o.credentials == "" || o.service == "" || o.issuer == "":
		return errors.New("--namespace, --credentials-namespace, --service and --issuer are required")
	case o.credentials == o.namespace:
		return errors.New("--credentials-namespace is apart from --namespace, where the proxy's keys and roots are")
	case strings.Count(o.issuer, "/") != 1 || strings.HasPrefix(o.issuer, "/") || strings.HasSuffix(o.issuer, "/"):
		return errors.New("--issuer is a ServiceAccount, as <namespace>/<name>")
	case o.address == "" || o.issueAddress == "" || o.address == o.issueAddress:
		return errors.New("--listen-address and --issue-address are two addresses: the issue surface is served apart (T-2)")
	case len(o.own) == 0:
		return errors.New("--own-ranges is required: the cluster's Service and Pod CIDRs, which the proxy connects to no " +
			"address of (SEC-4)")
	case o.kubeQPS <= 0 || o.kubeBurst <= 0:
		return errors.New("--kube-qps and --kube-burst are above zero")
	}
	return nil
}

// serve serves the tool surface on listener and the issue surface on issue (T-2). Either listener's end
// ends the proxy, so no replica serves one surface without the other, and serve returns once both have
// shut down, with the first one's error, or the other's where the first is none.
func serve(ctx context.Context, listener, issue net.Listener, tools, issues http.Handler,
	get func(*tls.ClientHelloInfo) (*tls.Certificate, error), log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 2)
	go func() { served <- replicaserving.Serve(ctx, issue, issues, get, log) }()
	go func() { served <- replicaserving.Serve(ctx, listener, tools, get, log) }()
	first := <-served
	cancel()
	return cmp.Or(first, <-served)
}

// apiServerKeys are the API server's keys for the proxy, read as interface 6 reads them.
type apiServerKeys struct {
	keys botkube.Keys
}

func (k apiServerKeys) Keys(ctx context.Context) (issuercredential.Issuer, error) {
	read, err := k.keys.Keys(ctx)
	return issuercredential.Issuer{URL: read.URL, Keys: read.Keys}, err
}

// issuerSubject is the sub of a ServiceAccount's tokens, of the ServiceAccount <namespace>/<name>.
func issuerSubject(serviceAccount string) string {
	return "system:serviceaccount:" + strings.Replace(serviceAccount, "/", ":", 1)
}

// serviceNames are the DNS names a Service is reached by from another namespace.
func serviceNames(service, namespace string) []string {
	return []string{service + "." + namespace + ".svc", service + "." + namespace + ".svc.cluster.local"}
}
