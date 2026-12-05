package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
	"github.com/garamsh/garam-bot/pkg/containerworkspace"
)

// daemonConfig is what the daemon subcommand's flags set.
type daemonConfig struct {
	options     daemon.Options
	apiSocket   string
	socketGroup int
	admitUIDs   []int
	hostDir     string
	// The container provider the daemon links: none where all are unset.
	containerHost   string
	helperImage     string
	workspaceImages map[string]string
	// Off unless the place's operator turns it on (ADR 0055).
	workspaceNetwork bool
}

// newDaemonCommand returns the "garam-bot daemon" subcommand: it serves one place's local API,
// interface 12, on its socket (ADR 0051).
func newDaemonCommand() *cobra.Command {
	var cfg daemonConfig
	command := &cobra.Command{
		Use:   "daemon",
		Short: "Serve one place's local API on its socket, and run its Bots in one host child \"garam-bot run\"",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(command.Context(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			cfg.options.Logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
			return runDaemon(ctx, cfg)
		},
	}
	flags := command.Flags()
	flags.StringVar(&cfg.apiSocket, "api-socket", v1alpha1.DefaultSocket, "the socket the local API is served on (T-2)")
	flags.IntVar(&cfg.socketGroup, "socket-group", -1, "the group the socket is shared with, mode 0660; unset, the socket is the daemon's account's alone, mode 0600 (T-3)")
	flags.IntSliceVar(&cfg.admitUIDs, "admit-uid", nil, "a uid admitted to the socket besides the daemon's own, repeated for each (T-4)")
	flags.StringVar(&cfg.options.StateDir, "state-dir", "/var/lib/garam-bot-daemon", "the directory what the place keeps across a restart is written to, the daemon's account's alone (DMN-4)")
	flags.StringVar(&cfg.options.DeclarationsDir, "declarations-dir", "/etc/garam-bot-daemon/declarations", "the directory of declaration files, one object each, read again as it changes (DMN-5)")
	flags.StringVar(&cfg.options.BindingsDir, "bindings-dir", "/etc/garam-bot-daemon/bindings", "the directory of binding files, one JSON binding each, read again as it changes (BIND-3)")
	flags.StringVar(&cfg.options.Namespace, "namespace", "default", "the one namespace the place holds (OBJ-1)")
	flags.StringVar(&cfg.options.Kind, "kind", v1alpha1.PlacePC, "the place's kind: pc or naruHost (PLACE-1)")
	flags.StringVar(&cfg.hostDir, "host-dir", "/run/garam-bot-daemon/host", "the directory of the host child's files: the trust and credential it reaches the daemon with, and its status; the daemon's account's alone")
	flags.StringVar(&cfg.containerHost, "container-host", "", "the container engine's socket, such as unix:///run/user/1000/podman/podman.sock, that the Bots' workspaces run on")
	flags.StringVar(&cfg.helperImage, "workspace-helper-image", "", "the workspace file helper's image, repository@sha256:<digest>")
	flags.StringToStringVar(&cfg.workspaceImages, "workspace-image", nil, "the image of a harness's workspaces, harness=image, repeated for each; with --container-host and --workspace-helper-image, or none of the three, and then the daemon serves no workspaces")

	flags.BoolVar(&cfg.workspaceNetwork, "workspace-network", false, "give each workspace made from then on the public IPv4 internet, and no private, link-local or host address; off, a workspace has no network")

	return command
}

// cutOffRetry is how long the daemon waits before it asks an engine that did not answer again.
const cutOffRetry = time.Second

// cutOffNetworks stops the networks of a place whose network is off, asking until the engine has
// answered or ctx ends: the daemon serves its Bots whether or not the engine is up yet.
func cutOffNetworks(ctx context.Context, provider *containerworkspace.Provider, logger *slog.Logger) {
	for {
		err := provider.CutOffNetworks(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		logger.Warn("cut off the workspaces' networks", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(cutOffRetry):
		}
	}
}

// workspacesOf links the container provider cfg's flags name for the place, nil where they name none.
// Where the place's network is off, it cuts off the networks the provider holds, until closed.
func workspacesOf(ctx context.Context, cfg daemonConfig, place string) (*daemon.WorkspaceProvider, func() error, error) {
	set := 0
	for _, given := range []bool{cfg.containerHost != "", cfg.helperImage != "", len(cfg.workspaceImages) > 0} {
		if given {
			set++
		}
	}
	switch set {
	case 0:
		if cfg.workspaceNetwork {
			return nil, nil, errors.New("--workspace-network needs --container-host, --workspace-helper-image and --workspace-image")
		}
		return nil, func() error { return nil }, nil
	case 3:
	default:
		return nil, nil, errors.New("--container-host, --workspace-helper-image and --workspace-image are set together")
	}
	provider, err := containerworkspace.New(containerworkspace.Config{Host: cfg.containerHost, Place: place, HelperImage: cfg.helperImage, PublicNetwork: cfg.workspaceNetwork})
	if err != nil {
		return nil, nil, fmt.Errorf("link the container provider: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cutOff := make(chan struct{})
	go func() {
		defer close(cutOff)
		cutOffNetworks(ctx, provider, cfg.options.Logger)
	}()
	closeProvider := func() error {
		cancel()
		<-cutOff
		return provider.Close()
	}
	return &daemon.WorkspaceProvider{Name: "container", Provider: provider, Images: cfg.workspaceImages}, closeProvider, nil
}

// runDaemon serves the place cfg names until ctx ends. The place is started before the socket is
// made, so that a client never reaches a socket whose place is not read yet. It returns once the host
// child has ended too.
func runDaemon(ctx context.Context, cfg daemonConfig) error {
	svc, err := daemon.NewService(cfg.options)
	if err != nil {
		return fmt.Errorf("start the place: %w", err)
	}
	listener, err := v1alpha1.Listen(cfg.apiSocket, cfg.socketGroup)
	if err != nil {
		return fmt.Errorf("make the socket %s: %w", cfg.apiSocket, err)
	}
	// Made after the socket, whose directory the default host directory is in: making that one first
	// would give the socket's the host directory's mode.
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the host child's executable: %w", err)
	}
	workspaces, closeProvider, err := workspacesOf(ctx, cfg, svc.Place().ID)
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	defer func() { _ = closeProvider() }()
	host, err := daemon.NewHostRunner(svc, daemon.HostRunnerOptions{
		Workspaces: workspaces,
		Executable: executable,
		Dir:        cfg.hostDir,
		// Messages waiting for a Bot outlive a restart, so they are not among the runtime files.
		InboxDir: filepath.Join(cfg.options.StateDir, "inbox"),
		Output:   os.Stderr,
		Logger:   cfg.options.Logger,
	})
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	ctx, cancel := context.WithCancel(ctx)
	hosted := make(chan struct{})
	go func() {
		defer close(hosted)
		host.Run(ctx)
	}()
	defer func() {
		cancel()
		<-hosted
	}()
	go svc.Run(ctx)
	admitted := append([]int{os.Geteuid()}, cfg.admitUIDs...)
	return daemon.Serve(ctx, listener, daemon.NewHandler(svc, admitted, cfg.options.Logger))
}
