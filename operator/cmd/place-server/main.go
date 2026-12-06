// Command place-server is garam-bot's server of a place's Bots' workspaces. It serves interface 7 on a
// listener and certificate of its own, runs the Pod provider and, where a naru fleet is configured,
// interface 3's naru Machine provider as the fleet's Machine API caller (garam-bot#1209), and issues the
// model and tool tokens of interfaces 5 and 8 for each Bot's workspace (ADR 0107 decision 1). It knows no
// controller: a place runs it with none.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/garamsh/garam-bot/operator/internal/certificate"
	certkube "github.com/garamsh/garam-bot/operator/internal/certificate/kube"
	credentialkube "github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
	"github.com/garamsh/garam-bot/operator/internal/workspaceaccess"
	workspacekube "github.com/garamsh/garam-bot/operator/internal/workspaceaccess/kube"
)

// requestTimeout bounds each request the place server makes to the API server for a Warning Event.
const requestTimeout = 30 * time.Second

// trustKey is the key of the trust ConfigMap the serving certificate is published under.
const trustKey = "ca.crt"

// The serving certificate's life, and how long a successor is published before it is served, so every
// Bot's process trusts it first.
const (
	servingValidity    = 90 * 24 * time.Hour
	servingPropagation = 10 * time.Minute
)

type options struct {
	releaseNamespace string
	releaseName      string
	watchNamespaces  string
	address          string
	service          string
	trustConfigMap   string
	botTokenAudience string
	naru             naruOptions
	workspaces       workspaceOptions
}

func main() {
	var o options
	flag.StringVar(&o.releaseNamespace, "release-namespace", "", "The namespace this release is installed in.")
	flag.StringVar(&o.releaseName, "release-name", "",
		"This release's name. A watched namespace is served only while its claim names <release-namespace>/<release-name>.")
	flag.StringVar(&o.watchNamespaces, "watch-namespaces", "",
		"Comma-separated namespaces whose Bots the place server serves, and caches. Nothing else is read.")
	flag.StringVar(&o.address, "listen-address", ":8444",
		"The address interface 7 is served on, for the Bots' processes of the watched namespaces.")
	flag.StringVar(&o.service, "service", "garam-place-server",
		"The Service in the release namespace the Bots' processes reach interface 7 by. The serving certificate names it.")
	flag.StringVar(&o.trustConfigMap, "trust-configmap", "garam-place-server-trust",
		"The ConfigMap in the release namespace the serving certificates are published to, under "+trustKey+
			". The chart creates it empty.")
	flag.StringVar(&o.botTokenAudience, "bot-token-audience", "garam-connector",
		"The audience of the bot token server's credential, one of the place's own, which a federated tool is "+
			"held unavailable for (TOK-1). It matches the manager's --bot-token-audience.")
	o.naru.register(flag.CommandLine)
	o.workspaces.register(flag.CommandLine)
	flag.Parse()
	o.workspaces.visit(flag.CommandLine)

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("place server stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options, log *slog.Logger) error {
	namespaces := watchedNamespaces(o.watchNamespaces)
	if o.releaseNamespace == "" || o.releaseName == "" || len(namespaces) == 0 {
		return errors.New("--release-namespace, --release-name and --watch-namespaces are all required")
	}
	if o.workspaces.namespace == "" {
		return errors.New("--workspace-namespace is required: the place server serves interface 7 and nothing else")
	}
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return fmt.Errorf("load the Kubernetes client configuration: %w", err)
	}
	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("build the Kubernetes client: %w", err)
	}
	naru, err := naruProvider(o.naru, kube, o.releaseNamespace, log)
	if err != nil {
		return err
	}
	if naru != nil {
		if err := naru.Establish(ctx); err != nil {
			return fmt.Errorf("establish the naru Machine provider: %w", err)
		}
		log.Info("the naru Machine provider is established")
	}
	objects, err := workspacekube.NewObjects(restConfig, namespaces)
	if err != nil {
		return err
	}
	release := workspaceaccess.Release{Namespace: o.releaseNamespace, Name: o.releaseName}
	workspaceRest, workspaceReads, workspaceKube, err := workspaceClients(restConfig)
	if err != nil {
		return err
	}
	liveBots, err := workspacekube.NewLiveBots(workspaceReads)
	if err != nil {
		return err
	}
	env := workspaceEnv{
		rest: workspaceRest, kube: workspaceKube, release: release, namespaces: namespaces,
		keys: workspaceKeys{credentialkube.Keys{Kube: kube}}, pods: workspacekube.Pods{Kube: workspaceKube},
		bots: workspacekube.Bots{
			Reader: objects.Reader(), Claims: objects, Release: o.releaseNamespace + "/" + o.releaseName,
		},
		liveBots: liveBots, service: o.service, address: o.address, botTokenAudience: o.botTokenAudience,
		log: log,
	}
	if naru != nil {
		env.naru = naru
	}
	workspaces, err := workspaceAccess(ctx, o.workspaces, env)
	if err != nil {
		return err
	}
	log.Info("interface 7 is served", "workspaceNamespace", o.workspaces.namespace)
	listener, err := net.Listen("tcp", o.address)
	if err != nil {
		return fmt.Errorf("listen for the bots' processes: %w", err)
	}
	server := certificate.Server{
		Handler:    workspaces.Handler(),
		CommonName: "garam place server",
		DNSNames:   serviceNames(o.service, o.releaseNamespace),
		Trust: certkube.TrustStore{
			Kube: kube, Namespace: o.releaseNamespace, Name: o.trustConfigMap, Key: trustKey,
		},
		Log: log, Now: time.Now, Validity: servingValidity, Propagation: servingPropagation,
	}
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return objects.Start(ctx) })
	if naru != nil {
		group.Go(func() error { return naru.Run(ctx) })
	}
	group.Go(func() error {
		if !objects.WaitForCacheSync(ctx) {
			_ = listener.Close()
			return ctx.Err()
		}
		return server.Serve(ctx, listener)
	})
	group.Go(func() error {
		if !objects.WaitForCacheSync(ctx) {
			return ctx.Err()
		}
		return workspaces.Run(ctx)
	})
	return group.Wait()
}

// workspaceKeys are the API server's keys for interface 7.
type workspaceKeys struct {
	keys credentialkube.Keys
}

func (k workspaceKeys) Keys(ctx context.Context) (workspaceaccess.Issuer, error) {
	read, err := k.keys.Keys(ctx)
	return workspaceaccess.Issuer{URL: read.URL, Keys: read.Keys}, err
}

// serviceNames are the DNS names a Service is reached by from another namespace.
func serviceNames(service, namespace string) []string {
	return []string{service + "." + namespace + ".svc", service + "." + namespace + ".svc.cluster.local"}
}

// watchedNamespaces reads --watch-namespaces: each name once, without blanks.
func watchedNamespaces(flagValue string) []string {
	var out []string
	for name := range strings.SplitSeq(flagValue, ",") {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
