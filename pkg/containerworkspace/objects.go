package containerworkspace

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

const (
	// labelPrefix starts the keys the provider marks its objects with. A caller's label may not
	// start with it (LABEL-1).
	labelPrefix = "garam-bot.garam.sh/"
	// labelPlace and labelWorkspace hold the place and the name of a workspace, on each of its
	// objects. A container that lacks either is not the provider's, whatever its name.
	labelPlace     = labelPrefix + "place"
	labelWorkspace = labelPrefix + "workspace"
	// labelSpec holds the spec a workspace was created with, as JSON, on its container.
	labelSpec = labelPrefix + "spec"

	helperDir  = "/.garam-bot/bin"
	helperPath = helperDir + "/workspacefile"
	// helperMount is where the helper's own container sees the volume it installs into.
	helperMount = "/helper"
)

// objectName is the name of a workspace's container, and the stem of its volumes' names.
func (p *Provider) objectName(name v1alpha1.Name) string {
	return "garam-" + p.cfg.Place + "-" + string(name)
}

// holderSuffix ends a holder's name. A workspace's name holds no dot, so no workspace's object
// has it.
const holderSuffix = ".net"

// holderName is the name of the container whose network namespace a networked workspace joins.
func (p *Provider) holderName(name v1alpha1.Name) string { return p.objectName(name) + holderSuffix }

// networkName is the name of the bridge network the place's holders are on.
func (p *Provider) networkName() string { return "garam-" + p.cfg.Place + ".net" }

func (p *Provider) dataVolume(name v1alpha1.Name) string   { return p.objectName(name) + "-data" }
func (p *Provider) helperVolume(name v1alpha1.Name) string { return p.objectName(name) + "-helper" }

// checkLabels refuses a spec whose labels use the provider's own keys.
func checkLabels(spec v1alpha1.Spec) error {
	for key := range spec.Labels {
		if strings.HasPrefix(key, labelPrefix) {
			return fmt.Errorf("%w: label %s is under %s, the provider's own", v1alpha1.ErrInvalid, key, labelPrefix)
		}
	}

	return nil
}

// objectLabels are the labels of each object of a workspace: the caller's and the provider's.
func (p *Provider) objectLabels(name v1alpha1.Name, spec v1alpha1.Spec) map[string]string {
	labels := maps.Clone(spec.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[labelPlace] = p.cfg.Place
	labels[labelWorkspace] = string(name)

	return labels
}

// rootUser reports whether an image's User runs as root, which an empty one does.
func rootUser(user string) bool {
	uid, _, _ := strings.Cut(user, ":")

	return uid == "" || uid == "0" || uid == "root"
}

// containerFor is the workspace's container: the network namespace mode names, no capability, and
// the resources its spec names. Its restart policy keeps a workspace that is meant to run running, and a Stop ends
// that until the next Start.
func (p *Provider) containerFor(name v1alpha1.Name, spec v1alpha1.Spec, mode container.NetworkMode) (*container.Config, *container.HostConfig, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, fmt.Errorf("encode spec: %w", err)
	}
	labels := p.objectLabels(name, spec)
	labels[labelSpec] = string(raw)
	values := spec.Env
	if p.mountsLogin(spec.Image) {
		labels[labelLogin] = p.cfg.LoginDir
		values = loginEnv()
		maps.Copy(values, spec.Env)
	}
	env := make([]string, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		env = append(env, k+"="+values[k])
	}
	host := &container.HostConfig{
		NetworkMode:   mode,
		CapDrop:       []string{"ALL"},
		SecurityOpt:   []string{"no-new-privileges"},
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: p.dataVolume(name), Target: v1alpha1.DataPath},
			{Type: mount.TypeVolume, Source: p.helperVolume(name), Target: helperDir, ReadOnly: true},
		},
	}
	if p.mountsLogin(spec.Image) {
		host.Mounts = append(host.Mounts, p.loginMount())
	}
	host.Memory = int64(spec.Resources.MemoryBytes)
	host.MemorySwap = host.Memory
	host.NanoCPUs = int64(spec.Resources.CPU) * 1_000_000_000

	return &container.Config{Image: spec.Image, Env: env, Labels: labels}, host, nil
}

// specOf reads the spec a container records.
func specOf(c container.InspectResponse) (v1alpha1.Spec, error) {
	var spec v1alpha1.Spec
	if err := json.Unmarshal([]byte(c.Config.Labels[labelSpec]), &spec); err != nil {
		return v1alpha1.Spec{}, fmt.Errorf("container %s: decode the spec it records: %w", c.Name, err)
	}

	return spec, nil
}

// dataDirArchive is a tar archive of the data directory, and of dirs beneath it, open to every
// user: a new volume is owned by root, and the image's user is not.
func dataDirArchive(dirs ...string) (*bytes.Reader, error) {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, dir := range append([]string{v1alpha1.DataPath}, dirs...) {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimPrefix(dir, "/") + "/", Mode: 0o777}); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	return bytes.NewReader(buf.Bytes()), nil
}
