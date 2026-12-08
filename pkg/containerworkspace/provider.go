package containerworkspace

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sync"

	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Config is what the place decides about its engine.
type Config struct {
	// Host is the engine's socket, such as unix:///run/user/1000/podman/podman.sock. Empty, the
	// environment decides as the docker CLI's does: DOCKER_HOST, else the default socket.
	Host string
	// Place names this provider's workspaces apart from another provider's on the same engine: a
	// DNS label, and a workspace of another place is not found.
	Place string
	// HelperImage is the workspace file helper's image, repository@sha256:<digest>
	// (build/workspacefile.Dockerfile). A workspace's image needs no shell and no cat.
	HelperImage string
	// PublicNetwork gives each workspace made from then on the public IPv4 internet, and nothing
	// private, link-local or of the engine's host (ADR 0055). Off, a workspace has its loopback alone.
	PublicNetwork bool
	// LoginDir is a folder of the engine's host holding the user's Claude login. Each workspace made
	// from LoginImage while it is set mounts it at LoginPath and keeps its HOME on the data volume
	// (ADR 0056). Empty, no workspace holds a login.
	LoginDir string
	// LoginImage is the one image whose workspaces get LoginDir, required with it.
	LoginImage string
}

var helperImagePattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

// Provider implements v1alpha1.Provider over an engine's API.
type Provider struct {
	cfg    Config
	engine *client.Client
	// creating serializes Create, which sets up two volumes and a container that a second Create
	// of the same name must not meet half made.
	creating sync.Mutex
}

var _ v1alpha1.Provider = (*Provider)(nil)

// New returns a Provider for the engine cfg.Host names. It does not reach the engine.
func New(cfg Config) (*Provider, error) {
	if _, err := v1alpha1.ParseName(cfg.Place); err != nil {
		return nil, errors.New("containerworkspace: the place is a DNS label")
	}
	if !helperImagePattern.MatchString(cfg.HelperImage) {
		return nil, fmt.Errorf("containerworkspace: helper image %q is not repository@sha256:<digest>", cfg.HelperImage)
	}
	if cfg.LoginDir != "" {
		if !path.IsAbs(cfg.LoginDir) || path.Clean(cfg.LoginDir) != cfg.LoginDir || cfg.LoginDir == "/" {
			return nil, fmt.Errorf("containerworkspace: login folder %q is not a clean absolute path below the root", cfg.LoginDir)
		}
		if cfg.LoginImage == "" {
			return nil, errors.New("containerworkspace: a login folder needs the image whose workspaces get it")
		}
	}
	opts := []client.Opt{client.FromEnv}
	if cfg.Host != "" {
		opts = append(opts, client.WithHost(cfg.Host))
	}
	engine, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("containerworkspace: engine client: %w", err)
	}

	return &Provider{cfg: cfg, engine: engine}, nil
}

// Close ends the provider's connections to the engine.
func (p *Provider) Close() error { return p.engine.Close() }

// Capabilities reports what the engine cannot do as false: it snapshots no volume (SNAP-3). Egress
// is the place's setting: where its network is on, the provider enforces the spec's rules as a filter
// in the workspace's own network namespace (NET-1); where it is off, a workspace has no network and
// the provider refuses any rule. PublicNetwork is the place's setting too.
func (p *Provider) Capabilities(context.Context) (v1alpha1.Capabilities, error) {
	return v1alpha1.Capabilities{Stdin: true, Labels: true, Egress: p.cfg.PublicNetwork, PublicNetwork: p.cfg.PublicNetwork}, nil
}
