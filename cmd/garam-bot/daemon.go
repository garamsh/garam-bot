package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
	"github.com/garamsh/garam-bot/internal/daemon/loginrun"
	"github.com/garamsh/garam-bot/pkg/containerworkspace"
)

// daemonConfig is what the daemon subcommand's flags set.
type daemonConfig struct {
	options     daemon.Options
	apiSocket   string
	socketGroup int
	admitUIDs   []int
	admitDir    string
	hostDir     string
	// The container provider the daemon links: none where all are unset.
	containerHost   string
	helperImage     string
	workspaceImages map[string]string
	// Off unless the place's operator turns it on (ADR 0055).
	workspaceNetwork bool
	// The host folder holding the user's login, empty where no workspace gets one (ADR 0056).
	userLoginDir string
	// The uids the place names as its login's (T-5); none, no peer reaches a login.
	loginUIDs []int
}

// loginHarness is the one harness whose workspaces get the user's login folder, which holds a
// Claude Code login.
const loginHarness = "claude-code"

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
	flags.StringVar(&cfg.admitDir, "admit-dir", "", "a directory of one file per admitted uid, named by the uid, read again every second; each such uid is also let reach the socket by a POSIX ACL (T-3, T-4)")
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
	flags.StringVar(&cfg.userLoginDir, "user-login-dir", "", "the place's login store, a folder of the engine's host the daemon writes the place owner's long-lived Claude token to, mounted read-only into each claude-code workspace made from then on, whose processes can read the token; only at a pc")
	flags.IntSliceVar(&cfg.loginUIDs, "login-uid", nil, "a uid the place names as its login's, repeated for each (T-5); a login is served to these uids alone, and the connector's own uid is refused")

	return command
}

// cutOffRetry is how long the daemon waits before it asks an engine that did not answer again.
const cutOffRetry = time.Second

// cutOff stops what the place has since turned off, its workspaces' networks and login folder,
// asking until the engine has answered or ctx ends: the daemon serves its Bots whether or not the
// engine is up yet.
func cutOff(ctx context.Context, provider *containerworkspace.Provider, logger *slog.Logger) {
	for {
		err := errors.Join(provider.CutOffNetworks(ctx), provider.CutOffLogins(ctx))
		if err == nil || ctx.Err() != nil {
			return
		}
		logger.Warn("cut off what the place has turned off", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(cutOffRetry):
		}
	}
}

// loginImageOf is the image whose workspaces get the user's login folder, empty where cfg names no
// folder. set counts the container provider's flags given.
func loginImageOf(cfg daemonConfig, set int) (string, error) {
	if cfg.userLoginDir == "" {
		return "", nil
	}
	// A subscription login is accepted at a PC alone (interface 2's MODEL-1).
	if cfg.options.Kind != v1alpha1.PlacePC {
		return "", errors.New("--user-login-dir is a pc's alone")
	}
	if set == 0 {
		return "", errors.New("--user-login-dir needs --container-host, --workspace-helper-image and --workspace-image")
	}
	image := cfg.workspaceImages[loginHarness]
	if image == "" && set == 3 {
		return "", fmt.Errorf("--user-login-dir needs --workspace-image %s=IMAGE", loginHarness)
	}

	return image, nil
}

// containerProvider is the name of the one workspace provider the daemon links, as a WorkspaceClass
// names it.
const containerProvider = "container"

// workspacesOf links the container provider cfg's flags name for the place, nil where they name none.
// It cuts off, until closed, what the provider holds of a network or login folder the place has
// turned off.
func workspacesOf(ctx context.Context, cfg daemonConfig, place string) (*daemon.WorkspaceProvider, func() error, error) {
	set := 0
	for _, given := range []bool{cfg.containerHost != "", cfg.helperImage != "", len(cfg.workspaceImages) > 0} {
		if given {
			set++
		}
	}
	loginImage, err := loginImageOf(cfg, set)
	if err != nil {
		return nil, nil, err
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
	link := func(place string, network bool) (*containerworkspace.Provider, error) {
		return containerworkspace.New(containerworkspace.Config{Host: cfg.containerHost, Place: place, HelperImage: cfg.helperImage, PublicNetwork: network, LoginDir: cfg.userLoginDir, LoginImage: loginImage})
	}
	provider, err := link(place, cfg.workspaceNetwork)
	if err != nil {
		return nil, nil, fmt.Errorf("link the container provider: %w", err)
	}
	linked := []*containerworkspace.Provider{provider}
	workspaces := &daemon.WorkspaceProvider{Name: containerProvider, Provider: provider, Images: cfg.workspaceImages}
	// With the network on, a Bot that declares no permissions.egress has its workspace from a provider
	// beside the first whose network is off: the engine takes the network off a workspace of the
	// place alone, and the place's network reaches a Bot only where it declares egress.
	if cfg.workspaceNetwork {
		isolated, err := link(place+isolatedPlaceSuffix, false)
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("link the container provider with no network: %w", err), provider.Close())
		}
		linked = append(linked, isolated)
		workspaces.Isolated = isolated
	}
	ctx, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	for _, p := range linked {
		done.Go(func() { cutOff(ctx, p, cfg.options.Logger) })
	}
	closeProvider := func() error {
		cancel()
		done.Wait()
		var errs []error
		for _, p := range linked {
			errs = append(errs, p.Close())
		}
		return errors.Join(errs...)
	}
	return workspaces, closeProvider, nil
}

// isolatedPlaceSuffix names the place of the provider whose network is off, apart from the place's.
const isolatedPlaceSuffix = "-isolated"

// daemonOptions is the place's options from cfg: its workspace provider, and the login it keeps. A
// login the place keeps is verified at the daemon's start and checked as LOGIN-2 says.
func daemonOptions(cfg daemonConfig) (daemon.Options, error) {
	opts := cfg.options
	opts.Version = version
	opts.WorkspaceNetwork = cfg.workspaceNetwork
	opts.WorkspaceImages = cfg.workspaceImages
	if cfg.containerHost != "" && cfg.helperImage != "" && len(cfg.workspaceImages) > 0 {
		opts.WorkspaceProviderName = containerProvider
	}
	// A login is the place owner's, and the connector that reaches everything else is refused it
	// (T-5, CLI-11).
	if err := daemon.RefuseConnectorLoginOwner(cfg.loginUIDs); err != nil {
		return daemon.Options{}, err
	}
	opts.LoginOwners = cfg.loginUIDs
	if cfg.userLoginDir != "" {
		runner, err := loginrun.New(loginrun.Config{
			Harness: loginHarness, Image: cfg.workspaceImages[loginHarness],
			Store: cfg.userLoginDir, EngineHost: cfg.containerHost,
			Logger: cfg.options.Logger,
		})
		if err != nil {
			return daemon.Options{}, err
		}
		opts.LoginHarnesses = []daemon.LoginHarness{runner}
		opts.LoginChecks = true
	}
	return opts, nil
}

// runDaemon serves the place cfg names until ctx ends. The place is started before the socket is
// made, so that a client never reaches a socket whose place is not read yet. It returns once the host
// child has ended too.
func runDaemon(ctx context.Context, cfg daemonConfig) error {
	opts, err := daemonOptions(cfg)
	if err != nil {
		return err
	}
	cfg.options = opts
	svc, err := daemon.NewService(cfg.options)
	if err != nil {
		return fmt.Errorf("start the place: %w", err)
	}
	if cfg.admitDir != "" {
		if err := daemon.UnshareSocketDir(cfg.apiSocket, cfg.socketGroup >= 0); err != nil {
			return err
		}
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
	admission := daemon.NewAdmission(daemon.AdmissionOptions{
		Dir:         cfg.admitDir,
		Static:      append([]int{os.Geteuid()}, cfg.admitUIDs...),
		Socket:      cfg.apiSocket,
		SocketGroup: cfg.socketGroup >= 0,
		Logger:      cfg.options.Logger,
	})
	// Read before the first request, so that a restart admits as the directory does.
	admission.Refresh()
	go admission.Run(ctx)
	return daemon.Serve(ctx, listener, daemon.NewHandler(svc, admission.UIDs, cfg.loginUIDs, cfg.options.Logger))
}
