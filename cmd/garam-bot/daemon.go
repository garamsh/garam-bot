package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// daemonConfig is what the daemon subcommand's flags set.
type daemonConfig struct {
	options     daemon.Options
	apiSocket   string
	socketGroup int
	admitUIDs   []int
}

// newDaemonCommand returns the "garam-bot daemon" subcommand: it serves one place's local API,
// interface 12, on its socket (ADR 0051).
func newDaemonCommand() *cobra.Command {
	var cfg daemonConfig
	command := &cobra.Command{
		Use:   "daemon",
		Short: "Serve one place's local API on its socket, from its declarations directory and what it keeps",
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

	return command
}

// runDaemon serves the place cfg names until ctx ends. The place is started before the socket is
// made, so that a client never reaches a socket whose place is not read yet.
func runDaemon(ctx context.Context, cfg daemonConfig) error {
	svc, err := daemon.NewService(cfg.options)
	if err != nil {
		return fmt.Errorf("start the place: %w", err)
	}
	listener, err := v1alpha1.Listen(cfg.apiSocket, cfg.socketGroup)
	if err != nil {
		return fmt.Errorf("make the socket %s: %w", cfg.apiSocket, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go svc.Run(ctx)
	admitted := append([]int{os.Geteuid()}, cfg.admitUIDs...)
	return daemon.Serve(ctx, listener, daemon.NewHandler(svc, admitted, cfg.options.Logger))
}
