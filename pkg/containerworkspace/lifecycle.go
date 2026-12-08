package containerworkspace

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// Create makes the workspace: its two volumes and its container, started (LIFE-1, LIFE-2).
func (p *Provider) Create(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec) (v1alpha1.Workspace, bool, error) {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if err := spec.Check(); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if err := checkLabels(spec); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if len(spec.Egress) > 0 {
		if !p.cfg.PublicNetwork {
			return v1alpha1.Workspace{}, false, fmt.Errorf("%w: the place has no network to enforce an egress rule", v1alpha1.ErrUnsupported)
		}
		if err := p.checkEgress(spec.Egress); err != nil {
			return v1alpha1.Workspace{}, false, err
		}
	}
	if spec.FromSnapshot != "" {
		return v1alpha1.Workspace{}, false, fmt.Errorf("%w: this provider takes no snapshot", v1alpha1.ErrUnsupported)
	}

	p.creating.Lock()
	defer p.creating.Unlock()
	existing, found, err := p.inspect(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if found {
		return p.createAgain(ctx, name, spec, existing)
	}
	if err := p.build(ctx, name, spec); err != nil {
		// What a failed Create made is not left, and ctx may be why it failed.
		if rmErr := p.remove(context.WithoutCancel(ctx), name); rmErr != nil {
			err = errors.Join(err, rmErr)
		}

		return v1alpha1.Workspace{}, false, err
	}
	ws, err := p.Get(ctx, name)

	return ws, err == nil, err
}

// build makes the objects of a workspace that has none, and starts its container.
func (p *Provider) build(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec) error {
	user, err := p.ensureImage(ctx, spec.Image)
	if err != nil {
		return err
	}
	if rootUser(user) {
		return fmt.Errorf("%w: the image runs as root (User %q), which no workspace may", v1alpha1.ErrInvalid, user)
	}
	// Volumes a failed Create of this name left are not this workspace's data.
	if err := p.removeVolumes(ctx, name); err != nil {
		return err
	}
	labels := p.objectLabels(name, spec)
	for _, volume := range []string{p.dataVolume(name), p.helperVolume(name)} {
		if _, err := p.engine.VolumeCreate(ctx, client.VolumeCreateOptions{Name: volume, Labels: labels}); err != nil {
			return fmt.Errorf("create volume %s: %w", volume, err)
		}
	}
	if err := p.installHelper(ctx, name); err != nil {
		return err
	}
	mode, err := p.networkMode(ctx, name, spec.Egress)
	if err != nil {
		return err
	}
	config, host, err := p.containerFor(name, spec, mode)
	if err != nil {
		return err
	}
	created, err := p.engine.ContainerCreate(ctx, client.ContainerCreateOptions{Name: p.objectName(name), Config: config, HostConfig: host})
	if err != nil {
		return fmt.Errorf("create container %s: %w", p.objectName(name), err)
	}
	var dirs []string
	if p.mountsLogin(spec.Image) {
		// HOME and the Bot's own CLAUDE_CONFIG_DIR, both on the data volume and writable (ADR 0058
		// decision 4).
		dirs = []string{homePath, configPath}
	}
	archive, err := dataDirArchive(dirs...)
	if err != nil {
		return err
	}
	if _, err := p.engine.CopyToContainer(ctx, created.ID, client.CopyToContainerOptions{DestinationPath: "/", Content: archive}); err != nil {
		return fmt.Errorf("open the data volume to the image's user: %w", err)
	}

	return p.startContainer(ctx, created.ID)
}

// ensureImage pulls ref unless the engine holds it, and returns the User the image runs as.
func (p *Provider) ensureImage(ctx context.Context, ref string) (string, error) {
	res, err := p.engine.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		pull, perr := p.engine.ImagePull(ctx, ref, client.ImagePullOptions{})
		if perr == nil {
			perr = pull.Wait(ctx)
		}
		if cerrdefs.IsNotFound(perr) {
			return "", fmt.Errorf("%w: image %s: %v", v1alpha1.ErrInvalid, ref, perr)
		}
		if perr != nil {
			return "", fmt.Errorf("pull %s: %w", ref, perr)
		}
		res, err = p.engine.ImageInspect(ctx, ref)
	}
	if err != nil {
		return "", fmt.Errorf("inspect image %s: %w", ref, err)
	}
	if res.Config == nil {
		return "", nil
	}

	return res.Config.User, nil
}

// installHelper copies the file helper into the workspace's helper volume, by running the helper
// image once with the volume mounted: the workspace's own image holds no copy.
func (p *Provider) installHelper(ctx context.Context, name v1alpha1.Name) error {
	if _, err := p.ensureImage(ctx, p.cfg.HelperImage); err != nil {
		return err
	}
	// The volume is new, so root owns it, and the helper image's own user cannot write to it.
	host := &container.HostConfig{
		NetworkMode:    container.NetworkMode("none"),
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		Mounts:         []mount.Mount{{Type: mount.TypeVolume, Source: p.helperVolume(name), Target: helperMount}},
	}
	config := &container.Config{Image: p.cfg.HelperImage, User: "0:0", Cmd: []string{"install", helperMount}}
	created, err := p.engine.ContainerCreate(ctx, client.ContainerCreateOptions{Config: config, HostConfig: host})
	if err != nil {
		return fmt.Errorf("create the helper's installer: %w", err)
	}
	defer func() {
		_, _ = p.engine.ContainerRemove(context.WithoutCancel(ctx), created.ID, client.ContainerRemoveOptions{Force: true})
	}()
	if err := p.startContainer(ctx, created.ID); err != nil {
		return err
	}
	wait := p.engine.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case res := <-wait.Result:
		if res.StatusCode != 0 {
			return fmt.Errorf("install the helper: exit %d", res.StatusCode)
		}
	case err := <-wait.Error:
		return fmt.Errorf("install the helper: %w", err)
	case <-ctx.Done():
		return ctx.Err()
	}

	return nil
}

// startContainer starts a container, which is not an error when it runs already.
func (p *Provider) startContainer(ctx context.Context, id string) error {
	if _, err := p.engine.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil && !cerrdefs.IsNotModified(err) {
		return fmt.Errorf("start container: %w", err)
	}

	return nil
}

// createAgain answers a Create of a name that has a container: the same spec is the same
// workspace, and another is a conflict.
func (p *Provider) createAgain(ctx context.Context, name v1alpha1.Name, spec v1alpha1.Spec, c container.InspectResponse) (v1alpha1.Workspace, bool, error) {
	if !p.ours(c, name) {
		return v1alpha1.Workspace{}, false, fmt.Errorf("%w: %s was made by another creator", v1alpha1.ErrConflict, name)
	}
	held, err := specOf(c)
	if err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if !v1alpha1.SameSpec(held, spec) {
		return v1alpha1.Workspace{}, false, fmt.Errorf("%w: %s holds another spec", v1alpha1.ErrConflict, name)
	}
	if err := p.refuseNetwork(ctx, name, c); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	if err := p.refuseLogin(ctx, name, c); err != nil {
		return v1alpha1.Workspace{}, false, err
	}
	ws, err := p.Get(ctx, name)

	return ws, false, err
}

// ours reports whether c is the container of the workspace name of this place.
func (p *Provider) ours(c container.InspectResponse, name v1alpha1.Name) bool {
	return c.Config != nil && c.Config.Labels[labelPlace] == p.cfg.Place && c.Config.Labels[labelWorkspace] == string(name)
}

// inspect returns the container named for the workspace, whoever made it.
func (p *Provider) inspect(ctx context.Context, name v1alpha1.Name) (container.InspectResponse, bool, error) {
	res, err := p.engine.ContainerInspect(ctx, p.objectName(name), client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return container.InspectResponse{}, false, nil
	}
	if err != nil {
		return container.InspectResponse{}, false, fmt.Errorf("inspect container %s: %w", p.objectName(name), err)
	}

	return res.Container, true, nil
}

// record returns the container of the workspace name and the spec it records, or ErrNotFound.
func (p *Provider) record(ctx context.Context, name v1alpha1.Name) (container.InspectResponse, v1alpha1.Spec, error) {
	if _, err := v1alpha1.ParseName(string(name)); err != nil {
		return container.InspectResponse{}, v1alpha1.Spec{}, err
	}
	c, found, err := p.inspect(ctx, name)
	if err != nil {
		return container.InspectResponse{}, v1alpha1.Spec{}, err
	}
	if !found || !p.ours(c, name) {
		return container.InspectResponse{}, v1alpha1.Spec{}, fmt.Errorf("%w: workspace %s", v1alpha1.ErrNotFound, name)
	}
	spec, err := specOf(c)

	return c, spec, err
}

// Get returns the workspace name (LIFE-2).
func (p *Provider) Get(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	c, spec, err := p.record(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, err
	}

	return workspaceOf(name, spec, c), nil
}

// List returns every workspace of the place, ordered by name (LIFE-2).
func (p *Provider) List(ctx context.Context) ([]v1alpha1.Workspace, error) {
	listed, err := p.engine.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", labelPlace+"="+p.cfg.Place)})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	list := make([]v1alpha1.Workspace, 0, len(listed.Items))
	for _, item := range listed.Items {
		name := v1alpha1.Name(item.Labels[labelWorkspace])
		// A network holder is the place's too, and is no workspace.
		if name == "" {
			continue
		}
		// A container gone since the listing was made is gone from the list too.
		c, found, err := p.inspect(ctx, name)
		if err != nil {
			return nil, err
		}
		if !found || !p.ours(c, name) {
			continue
		}
		spec, err := specOf(c)
		if err != nil {
			return nil, err
		}
		list = append(list, workspaceOf(name, spec, c))
	}
	slices.SortFunc(list, func(a, b v1alpha1.Workspace) int { return strings.Compare(string(a.Name), string(b.Name)) })

	return list, nil
}

// workspaceOf reads a workspace from its container, and answers its env as Redacted.
func workspaceOf(name v1alpha1.Name, spec v1alpha1.Spec, c container.InspectResponse) v1alpha1.Workspace {
	redacted := make(map[string]string, len(spec.Env))
	for k := range spec.Env {
		redacted[k] = v1alpha1.Redacted
	}
	if len(spec.Env) == 0 {
		redacted = nil
	}
	spec.Env = redacted

	return v1alpha1.Workspace{Name: name, Spec: spec, Status: statusOf(c.State)}
}

func statusOf(s *container.State) v1alpha1.Status {
	if s == nil {
		return v1alpha1.Status{Phase: v1alpha1.PhaseUnknown, Reason: "the engine reports no state"}
	}
	switch s.Status {
	case container.StateRunning:
		return v1alpha1.Status{Phase: v1alpha1.PhaseRunning}
	case container.StateCreated:
		return v1alpha1.Status{Phase: v1alpha1.PhasePending, Reason: "starting"}
	case container.StateRestarting:
		return v1alpha1.Status{Phase: v1alpha1.PhasePending, Reason: fmt.Sprintf("restarting after exit %d", s.ExitCode)}
	case container.StatePaused:
		return v1alpha1.Status{Phase: v1alpha1.PhaseUnknown, Reason: "the container is paused"}
	case container.StateRemoving:
		return v1alpha1.Status{Phase: v1alpha1.PhaseStopping, Reason: "being removed"}
	case container.StateExited, container.StateDead:
		switch {
		case s.Error != "":
			return v1alpha1.Status{Phase: v1alpha1.PhaseFailed, Reason: s.Error}
		case s.OOMKilled:
			return v1alpha1.Status{Phase: v1alpha1.PhaseFailed, Reason: "killed for memory"}
		case s.Status == container.StateDead:
			return v1alpha1.Status{Phase: v1alpha1.PhaseFailed, Reason: "the engine could not remove the container"}
		}

		return v1alpha1.Status{Phase: v1alpha1.PhaseStopped}
	}

	return v1alpha1.Status{Phase: v1alpha1.PhaseUnknown, Reason: fmt.Sprintf("container state %q", s.Status)}
}

// Start starts the workspace's container (LIFE-3).
func (p *Provider) Start(ctx context.Context, name v1alpha1.Name) (v1alpha1.Workspace, error) {
	c, _, err := p.record(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, err
	}
	if err := p.refuseNetwork(ctx, name, c); err != nil {
		return v1alpha1.Workspace{}, err
	}
	if err := p.refuseLogin(ctx, name, c); err != nil {
		return v1alpha1.Workspace{}, err
	}
	if networked(c) {
		if err := p.restoreNetwork(ctx, name, c); err != nil {
			return v1alpha1.Workspace{}, err
		}
	}
	if err := p.startContainer(ctx, c.ID); err != nil {
		return v1alpha1.Workspace{}, err
	}

	return p.Get(ctx, name)
}

// Stop ends the workspace's container after grace and keeps it and its volumes (LIFE-3).
func (p *Provider) Stop(ctx context.Context, name v1alpha1.Name, grace time.Duration) (v1alpha1.Workspace, error) {
	c, _, err := p.record(ctx, name)
	if err != nil {
		return v1alpha1.Workspace{}, err
	}
	seconds := int(math.Ceil(grace.Seconds()))
	if _, err := p.engine.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &seconds}); err != nil && !cerrdefs.IsNotModified(err) {
		return v1alpha1.Workspace{}, fmt.Errorf("stop container %s: %w", c.Name, err)
	}
	if networked(c) {
		if err := p.stopHolder(ctx, name); err != nil {
			return v1alpha1.Workspace{}, err
		}
	}

	return p.Get(ctx, name)
}

// Delete removes the workspace's container and volumes (LIFE-4).
func (p *Provider) Delete(ctx context.Context, name v1alpha1.Name) error {
	if _, _, err := p.record(ctx, name); err != nil {
		if errors.Is(err, v1alpha1.ErrNotFound) {
			return nil
		}

		return err
	}

	return p.remove(ctx, name)
}

// remove removes whatever of the workspace's objects exists, which only a workspace of this
// place's name may be: the caller has checked that, or made the objects itself.
func (p *Provider) remove(ctx context.Context, name v1alpha1.Name) error {
	_, err := p.engine.ContainerRemove(ctx, p.objectName(name), client.ContainerRemoveOptions{Force: true})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove container %s: %w", p.objectName(name), err)
	}
	if err := p.removeHolder(ctx, name); err != nil {
		return err
	}

	return p.removeVolumes(ctx, name)
}

func (p *Provider) removeVolumes(ctx context.Context, name v1alpha1.Name) error {
	for _, volume := range []string{p.dataVolume(name), p.helperVolume(name)} {
		if _, err := p.engine.VolumeRemove(ctx, volume, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove volume %s: %w", volume, err)
		}
	}

	return nil
}
