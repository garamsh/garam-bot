package containerworkspace

import (
	"context"
	"fmt"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

const (
	// LoginPath is where a workspace sees the user's login folder, and what CLAUDE_CONFIG_DIR
	// names in it (ADR 0056).
	LoginPath = "/claude-login"
	// homePath is a login workspace's HOME, on the data volume, so that it outlives the container.
	homePath = v1alpha1.DataPath + "/.home"
	// labelLogin holds the host folder a workspace's container mounts, on a container that has one.
	labelLogin = labelPrefix + "login"
)

// mountsLogin reports whether a workspace made now from image gets the user's login folder.
func (p *Provider) mountsLogin(image string) bool {
	return p.cfg.LoginDir != "" && image == p.cfg.LoginImage
}

// loginEnv is what a login workspace's environment adds, beneath what its spec sets.
func loginEnv() map[string]string {
	return map[string]string{"HOME": homePath, "CLAUDE_CONFIG_DIR": LoginPath}
}

// loginMount binds the folder read-only: the daemon alone writes the place's login, so no Bot may
// change it for the others (ADR 0058 decision 4). The engine reads the path, so the provider's
// account need not reach it, and it refuses a folder that is not there instead of making one.
func (p *Provider) loginMount() mount.Mount {
	return mount.Mount{Type: mount.TypeBind, Source: p.cfg.LoginDir, Target: LoginPath, ReadOnly: true}
}

// staleLogin reports whether a container mounts a login folder the place no longer names.
func (p *Provider) staleLogin(labels map[string]string) bool {
	held := labels[labelLogin]

	return held != "" && held != p.cfg.LoginDir
}

// refuseLogin refuses a workspace that mounts a login folder the place no longer names, and stops
// it: an engine takes no mount from a container, so the workspace is deleted to be made again.
func (p *Provider) refuseLogin(ctx context.Context, name v1alpha1.Name, c container.InspectResponse) error {
	if !p.staleLogin(c.Config.Labels) {
		return nil
	}
	if err := p.stopContainer(ctx, c.ID); err != nil {
		return err
	}

	return fmt.Errorf("%w: %s was made with a login folder the place no longer names: delete it", v1alpha1.ErrConflict, name)
}

// CutOffLogins stops the place's running workspaces that mount a login folder the place no longer
// names, so that turning the setting off takes the login from them while they still run.
func (p *Provider) CutOffLogins(ctx context.Context) error {
	listed, err := p.engine.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", labelPlace+"="+p.cfg.Place)})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, item := range listed.Items {
		if !p.staleLogin(item.Labels) {
			continue
		}
		if err := p.stopContainer(ctx, item.ID); err != nil {
			return err
		}
	}

	return nil
}
