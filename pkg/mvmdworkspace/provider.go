package mvmdworkspace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"

	runtimeapi "github.com/garamsh/mvmd/lib/runtimeapi"
	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Config is what the place decides about its node.
type Config struct {
	// Socket is the path of mvmd's runtime API socket.
	Socket string
	// Place names this provider's workspaces apart from another client's Machines on the same
	// node: a DNS label, and a workspace of another place is not found.
	Place string
	// Gateway is the address the node's configuration gives the host side of each Machine's
	// network. It is the source the host reaches a Machine from, so the only one Dial's ingress
	// rule admits.
	Gateway netip.Addr
	// RootDiskBytes is the size of each Machine's root disk, which holds nothing that is kept.
	RootDiskBytes uint64
}

func (c Config) check() error {
	if _, err := v1alpha1.ParseName(c.Place); err != nil {
		return errors.New("mvmdworkspace: the place is a DNS label")
	}
	if !c.Gateway.IsValid() {
		return errors.New("mvmdworkspace: the gateway address is not set")
	}
	if c.RootDiskBytes == 0 {
		return errors.New("mvmdworkspace: the root disk size is zero")
	}

	return nil
}

// Provider implements v1alpha1.Provider over mvmd's runtime API.
type Provider struct {
	cfg    Config
	client mvmd.RuntimeServiceClient
	dialer func(ctx context.Context, network, address string) (net.Conn, error)
	// writes is false while the mvmd this module is built against writes a file through a
	// symbolic link and makes no directory, which FILE-3 and FILE-4 forbid.
	// TODO(sauce): remove with the re-pin to a lib/runtimeapi release that carries mvmd#854.
	writes bool
	// changing serializes the calls that make or remove a workspace's disk and Machine, which
	// another of the same name must not meet half made.
	changing sync.Mutex

	stop  context.CancelFunc
	close func() error
	done  chan struct{}
}

var _ v1alpha1.Provider = (*Provider)(nil)

// New connects to mvmd and returns a Provider, which keeps the node's fencing deadline renewed
// until Close. ctx bounds the connecting alone.
func New(ctx context.Context, cfg Config) (*Provider, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	conn, err := runtimeapi.Dial(ctx, cfg.Socket)
	if err != nil {
		return nil, fmt.Errorf("mvmdworkspace: %w", err)
	}
	p := newProvider(cfg, mvmd.NewRuntimeServiceClient(conn))
	p.close = conn.Close
	renewing, stop := context.WithCancel(context.Background())
	p.stop = stop
	go p.keepDeadline(renewing, renewEvery)

	return p, nil
}

func newProvider(cfg Config, client mvmd.RuntimeServiceClient) *Provider {
	return &Provider{cfg: cfg, client: client, dialer: (&net.Dialer{}).DialContext, done: make(chan struct{})}
}

// Close stops renewing the deadline and ends the connection to mvmd. The Machines run on until
// the deadline last renewed passes.
func (p *Provider) Close() error {
	p.stop()
	<-p.done

	return p.close()
}

// Capabilities reports no Stdin: mvmd's Exec takes no input (EXEC-2).
func (p *Provider) Capabilities(context.Context) (v1alpha1.Capabilities, error) {
	return v1alpha1.Capabilities{Snapshot: true, Egress: true, Labels: true}, nil
}
