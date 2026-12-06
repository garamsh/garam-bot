package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	botv1 "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/operator/internal/controller"
	credentialkube "github.com/garamsh/garam-bot/operator/internal/issuercredential/kube"
	"github.com/garamsh/garam-bot/operator/internal/ownaudience"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(botv1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	var bots botOptions
	flag.StringVar(&bots.image, "bot-image", "",
		"The garam-bot runtime image every Bot's Pod runs, by digest. Required wherever the Bot kind is served.")
	flag.StringVar(&bots.watchNamespaces, "watch-namespaces", "",
		"Comma-separated namespaces the manager caches and acts in, beside release-namespace. Unset caches "+
			"every namespace.")
	flag.StringVar(&bots.releaseNamespace, "release-namespace", "",
		"The connector chart's release namespace, where the connector publishes its trust bundle. Required "+
			"wherever the Bot kind is served.")
	flag.StringVar(&bots.releaseName, "release-name", "",
		"The connector chart's release name. A Bot is built only in a namespace whose claim names "+
			"<release-namespace>/<release-name>. Required wherever the Bot kind is served.")
	flag.StringVar(&bots.connectorURL, "connector-url", "",
		"The connector as a Bot's runtime reaches it, such as https://garam-connector.<release-namespace>.svc:8443. "+
			"Unset where the chart runs no connector: no Bot then reaches one, and none gets a workspace.")
	flag.StringVar(&bots.trustConfigMap, "trust-configmap", "garam-connector-trust",
		"The ConfigMap in release-namespace the connector publishes its serving certificates to, under ca.crt, "+
			"copied into each Bot's namespace.")
	flag.StringVar(&bots.audience, "bot-token-audience", "garam-connector",
		"The audience of the ServiceAccount token projected into each garam-owned Bot's Pod for the "+
			"connector's bot token server (interface 6).")
	flag.StringVar(&bots.workspaceAudience, "workspace-audience", "garam-workspace",
		"The audience of the ServiceAccount token projected into every Bot's Pod for the connector's "+
			"workspace access (interface 7). It matches the connector's --workspace-audience.")
	flag.StringVar(&bots.toolCredentialsNamespace, "tool-credentials-namespace", "",
		"The namespace the manager copies each Bot's tool Secret and tool catalog into for the chart's tool proxy. "+
			"Unset where the proxy is off: no Bot's tools are then copied.")
	flag.Func("api-audience",
		"An audience the API server accepts beyond its ServiceAccount issuer, once per audience: each other "+
			"--api-audiences. No Bot's Pod is given a subject for a federated tool of one, nor of an audience of "+
			"the place's own services (operator ADR 0106). It matches the connector's --api-audience.",
		func(audience string) error {
			if audience == "" {
				return errors.New("an empty audience")
			}
			bots.apiAudiences = append(bots.apiAudiences, audience)
			return nil
		})
	flag.StringVar(&bots.mailbox.URL, "mailbox-url", "",
		"garam's machine listener as a Bot's Pod dials it, which a garam-owned Bot long-polls its mailbox at for its "+
			"tasks. Unset gives a garam-owned Bot no task. Given with mailbox-origin and garam-root-configmap.")
	flag.StringVar(&bots.mailbox.Origin, "mailbox-origin", "",
		"garam's machine origin, which a mailbox poll's proofs name and every message's signature is issued by.")
	flag.StringVar(&bots.mailbox.RootConfigMap, "garam-root-configmap", "",
		"The ConfigMap in release-namespace holding the root garam's certificate chains to, copied to each "+
			"garam-owned Bot given a mailbox.")
	flag.StringVar(&bots.mailbox.RootKey, "garam-root-key", "ca.crt", "The key of garam-root-configmap holding the root.")
	flag.StringVar(&bots.mailbox.Proxy, "bot-https-proxy", "",
		"The proxy a garam-owned Bot's Pod reaches garam's machine listener through, its HTTPS_PROXY. Unset, it "+
			"dials garam directly.")
	flag.StringVar(&bots.mailbox.NoProxy, "bot-no-proxy", "",
		"What a garam-owned Bot's Pod reaches directly where bot-https-proxy is set, its NO_PROXY.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.24.1/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.24.1/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	restConfig := ctrl.GetConfigOrDie()
	// The kinds served decide the reconcilers, once at start (ADR 0090 decision 4).
	served, err := servedKinds(restConfig)
	if err != nil {
		setupLog.Error(err, "Failed to read the kinds the API server serves")
		os.Exit(1)
	}
	setupLog.Info("Kinds served", "bot", served.bot)

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		Cache:                  cacheOptions(bots),
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "b97af7b3.garam.sh",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	if served.bot {
		if err := setupBots(mgr, bots); err != nil {
			setupLog.Error(err, "Failed to create controller", "controller", "bot")
			os.Exit(1)
		}
		setupLog.Info("Started the reconciler", "controller", "bot")
	}

	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}

// served is which of the kinds the manager reconciles the API server serves.
type served struct {
	bot bool
}

// servedKinds asks the API server's discovery whether it serves the Bot.
func servedKinds(config *rest.Config) (served, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return served{}, fmt.Errorf("build the discovery client: %w", err)
	}
	serves := func(groupVersion, kind string) (bool, error) {
		resources, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("discover %s: %w", groupVersion, err)
		}
		for _, resource := range resources.APIResources {
			if resource.Kind == kind {
				return true, nil
			}
		}
		return false, nil
	}
	var found served
	if found.bot, err = serves(botv1.GroupVersion.String(), "Bot"); err != nil {
		return served{}, err
	}
	return found, nil
}

// botOptions are the flags the Bot reconciler is built from.
type botOptions struct {
	image, watchNamespaces, releaseNamespace, releaseName, connectorURL, trustConfigMap, audience string
	workspaceAudience, toolCredentialsNamespace                                                   string
	apiAudiences                                                                                  []string
	mailbox                                                                                       controller.Mailbox
}

// trustKey is the key of the connector's trust ConfigMap its serving certificates are published under.
const trustKey = "ca.crt"

// cacheOptions is what the manager caches. It reads one Lease of a namespace, its claim. Where
// watch-namespaces is set, it caches those namespaces alone, and the connector's trust ConfigMap in the
// release namespace, so each program's Roles name all it reads (ADR 0091 decision 1).
func cacheOptions(bots botOptions) cache.Options {
	claim := fields.OneTermEqualSelector("metadata.name", controller.ClaimLeaseName)
	options := cache.Options{ByObject: map[client.Object]cache.ByObject{&coordinationv1.Lease{}: {Field: claim}}}
	if bots.watchNamespaces == "" {
		return options
	}
	namespaces := map[string]cache.Config{}
	for name := range strings.SplitSeq(bots.watchNamespaces, ",") {
		if name = strings.TrimSpace(name); name != "" {
			namespaces[name] = cache.Config{}
		}
	}
	options.DefaultNamespaces = namespaces
	if _, watched := namespaces[bots.releaseNamespace]; bots.releaseNamespace != "" && !watched {
		configMaps := maps.Clone(namespaces)
		configMaps[bots.releaseNamespace] = cache.Config{
			FieldSelector: fields.OneTermEqualSelector("metadata.name", bots.trustConfigMap),
		}
		options.ByObject[&corev1.ConfigMap{}] = cache.ByObject{Namespaces: configMaps}
	}
	return options
}

// setupBots sets the Bot reconciler up with mgr. It needs no garam address or key (ADR 0090 decision 1).
func setupBots(mgr ctrl.Manager, bots botOptions) error {
	if bots.image == "" || bots.releaseNamespace == "" || bots.releaseName == "" {
		return errors.New("bot-image, release-namespace and release-name are required wherever the Bot kind " +
			"is served")
	}
	var mailbox *controller.Mailbox
	switch m := bots.mailbox; {
	case m.URL == "" && m.Origin == "" && m.RootConfigMap == "":
	case m.URL == "" || m.Origin == "" || m.RootConfigMap == "" || bots.connectorURL == "":
		return errors.New("mailbox-url, mailbox-origin and garam-root-configmap are given together, and with connector-url")
	default:
		mailbox = &m
	}
	if mailbox == nil && (bots.mailbox.Proxy != "" || bots.mailbox.NoProxy != "") {
		return errors.New("bot-https-proxy and bot-no-proxy need mailbox-url")
	}
	r := &controller.BotReconciler{
		Client:            mgr.GetClient(),
		Mailbox:           mailbox,
		Scheme:            mgr.GetScheme(),
		Image:             bots.image,
		Release:           bots.releaseNamespace + "/" + bots.releaseName,
		TrustNamespace:    bots.releaseNamespace,
		TrustConfigMap:    bots.trustConfigMap,
		TrustKey:          trustKey,
		ConnectorURL:      bots.connectorURL,
		Audience:          bots.audience,
		WorkspaceAudience: bots.workspaceAudience,
	}
	if mailbox != nil {
		// garam's root is read and watched through a cache of its own, holding that ConfigMap alone, as
		// the manager's cache holds one ConfigMap of the release namespace already.
		options := controller.RootCacheOptions(bots.releaseNamespace, bots.mailbox.RootConfigMap)
		options.Scheme, options.Mapper = mgr.GetScheme(), mgr.GetRESTMapper()
		root, err := cache.New(mgr.GetConfig(), options)
		if err != nil {
			return fmt.Errorf("garam's root cache: %w", err)
		}
		if err := mgr.Add(root); err != nil {
			return err
		}
		r.RootCache = root
	}
	if bots.toolCredentialsNamespace != "" {
		if err := setupTools(mgr, r, bots); err != nil {
			return err
		}
	}
	return r.SetupWithManager(mgr)
}

// toolAudiences are the audiences the place's own services accept, as the connector reads them too:
// interface 7's, interface 6's, the model gateway's, the tool proxy's, and the API server's
// --api-audiences. No Bot's Pod is given a subject for a federated tool of one (TOK-1, ADR 0106).
func toolAudiences(bots botOptions) []string {
	return ownaudience.Of(bots.workspaceAudience, bots.audience, bots.apiAudiences)
}

// setupTools has r copy each Bot's tools into the tool credentials' namespace, and adds the sweep of a
// removed Bot's. Both read that namespace, and a secretRef tool's Secret, live, so the manager caches
// no Secret (operator ADR 0101 decisions 3 and 4).
func setupTools(mgr ctrl.Manager, r *controller.BotReconciler, bots botOptions) error {
	kube, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return fmt.Errorf("the API server's client: %w", err)
	}
	keys := credentialkube.Keys{Kube: kube}
	r.Tools = &controller.Tools{
		Namespace: bots.toolCredentialsNamespace, Reader: mgr.GetAPIReader(),
		Audiences: toolAudiences(bots),
		Issuer: func(ctx context.Context) (string, error) {
			issuer, err := keys.Keys(ctx)
			return issuer.URL, err
		},
	}
	var watched map[string]bool
	if bots.watchNamespaces != "" {
		watched = map[string]bool{}
		for name := range strings.SplitSeq(bots.watchNamespaces, ",") {
			if name = strings.TrimSpace(name); name != "" {
				watched[name] = true
			}
		}
	}
	return mgr.Add(&controller.ToolSweep{
		Namespace: bots.toolCredentialsNamespace, Watched: watched,
		Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(),
	})
}
