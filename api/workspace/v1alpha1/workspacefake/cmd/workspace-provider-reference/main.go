// Command workspace-provider-reference serves interface 3's reference implementation,
// workspacefake, over the wire at a Unix socket. It keeps its state in memory and holds it for its
// own life only (../README.md, WIRE-8).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacewire"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("workspace-provider-reference", flag.ContinueOnError)
	endpoint := flags.String("endpoint", "", "the socket to serve, unix://<absolute path>.sock")
	name := flags.String("name", "reference", "the provider's name, which Info answers")
	capabilities := flags.String("capabilities", "snapshot,egress,stdin,labels,public-network", "the capabilities offered, empty for none")
	if err := flags.Parse(args); err != nil {
		return err
	}
	caps, err := parseCapabilities(*capabilities)
	if err != nil {
		return err
	}
	listener, err := workspacewire.Listen(*endpoint)
	if err != nil {
		return err
	}
	server := grpc.NewServer()
	workspacewire.Register(server, workspacefake.New(caps),
		workspacewire.Info{Name: *name, SpecRelease: v1alpha1.SpecRelease, Version: "workspacefake"})
	// Stop, not GracefulStop: an open Dial stream ends only when a side closes it.
	go func() { <-ctx.Done(); server.Stop() }()
	if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}

	return nil
}

func parseCapabilities(list string) (v1alpha1.Capabilities, error) {
	var caps v1alpha1.Capabilities
	if list == "" {
		return caps, nil
	}
	for _, capability := range strings.Split(list, ",") {
		switch capability {
		case "snapshot":
			caps.Snapshot = true
		case "public-network":
			caps.PublicNetwork = true
		case "egress":
			caps.Egress = true
		case "stdin":
			caps.Stdin = true
		case "labels":
			caps.Labels = true
		default:
			return caps, fmt.Errorf("unknown capability %q", capability)
		}
	}

	return caps, nil
}
