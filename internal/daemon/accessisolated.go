package daemon

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// The prefixes of a workspace's name. A Bot that declares no permissions.egress has the isolated
// one where the daemon links a second provider, so its workspace is made where no network is on.
const (
	namePrefix         = "gb-"
	isolatedNamePrefix = "gi-"
)

// routed is the provider of a place whose network is on and the one beside it whose network is off,
// as one provider: a workspace is where its name's prefix says. The engine cannot take a network
// off one workspace of a provider that turned it on (interface 3's NET-1 names the place's setting
// alone), so each Bot's workspace is made by the provider that gives it what the Bot declared.
type routed struct{ public, isolated workspace.Provider }

func (r routed) of(name workspace.Name) workspace.Provider {
	if strings.HasPrefix(string(name), isolatedNamePrefix) {
		return r.isolated
	}
	return r.public
}

// Capabilities are the provider's of the place's network, which a Bot that declares egress reaches.
func (r routed) Capabilities(ctx context.Context) (workspace.Capabilities, error) {
	return r.public.Capabilities(ctx)
}

func (r routed) Create(ctx context.Context, name workspace.Name, spec workspace.Spec) (workspace.Workspace, bool, error) {
	return r.of(name).Create(ctx, name, spec)
}

func (r routed) Get(ctx context.Context, name workspace.Name) (workspace.Workspace, error) {
	return r.of(name).Get(ctx, name)
}

func (r routed) List(ctx context.Context) ([]workspace.Workspace, error) {
	public, err := r.public.List(ctx)
	if err != nil {
		return nil, err
	}
	isolated, err := r.isolated.List(ctx)
	if err != nil {
		return nil, err
	}
	return append(public, isolated...), nil
}

func (r routed) Start(ctx context.Context, name workspace.Name) (workspace.Workspace, error) {
	return r.of(name).Start(ctx, name)
}

func (r routed) Stop(ctx context.Context, name workspace.Name, grace time.Duration) (workspace.Workspace, error) {
	return r.of(name).Stop(ctx, name, grace)
}

func (r routed) Delete(ctx context.Context, name workspace.Name) error {
	return r.of(name).Delete(ctx, name)
}

func (r routed) Exec(ctx context.Context, name workspace.Name, req workspace.ExecRequest) (workspace.ExecResult, error) {
	return r.of(name).Exec(ctx, name, req)
}

func (r routed) ReadFile(ctx context.Context, name workspace.Name, path string) ([]byte, error) {
	return r.of(name).ReadFile(ctx, name, path)
}

func (r routed) WriteFile(ctx context.Context, name workspace.Name, path string, content []byte) error {
	return r.of(name).WriteFile(ctx, name, path, content)
}

func (r routed) Dial(ctx context.Context, name workspace.Name, port uint16) (net.Conn, error) {
	return r.of(name).Dial(ctx, name, port)
}

func (r routed) Snapshot(ctx context.Context, name workspace.Name, of workspace.Name) (workspace.Snapshot, bool, error) {
	return r.of(name).Snapshot(ctx, name, of)
}

func (r routed) GetSnapshot(ctx context.Context, name workspace.Name) (workspace.Snapshot, error) {
	return r.of(name).GetSnapshot(ctx, name)
}

func (r routed) DeleteSnapshot(ctx context.Context, name workspace.Name) error {
	return r.of(name).DeleteSnapshot(ctx, name)
}

// otherRoute is the name the same workspace has at the other provider.
func otherRoute(name workspace.Name) workspace.Name {
	if rest, isolated := strings.CutPrefix(string(name), isolatedNamePrefix); isolated {
		return workspace.Name(namePrefix + rest)
	}
	return workspace.Name(isolatedNamePrefix + strings.TrimPrefix(string(name), namePrefix))
}

// dropOtherRoute deletes the workspace a Bot had at the other provider before its egress declaration
// changed, so that none is left holding the network the Bot no longer declares, or the data of one
// it no longer reaches. Its data does not follow the Bot.
func (s *accessServer) dropOtherRoute(ctx context.Context, c caller, name workspace.Name) error {
	other := otherRoute(name)
	err := s.workspace.Provider.Delete(ctx, other)
	if err != nil && !errors.Is(err, workspace.ErrNotFound) {
		return providerError(err)
	}
	if err == nil {
		c.place.RemoveWorkspace(string(other))
	}
	return nil
}
