package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// stateFile is the file of the state directory the place is kept in.
const stateFile = "state.json"

// kept is what DMN-4 keeps across a restart: the place's id (PLACE-1), the objects and bindings of
// origin api, and the stop flags. It holds no registration and no key (REG-6, CRED-3), and interface
// 1 names a secret only by reference (SEC-1), so it holds no secret value.
type kept struct {
	PlaceID  string             `json:"placeId"`
	Objects  []keptObject       `json:"objects"`
	Stopped  []string           `json:"stopped"`
	Bindings []v1alpha1.Binding `json:"bindings"`
	// BotUIDs is the identity of each Bot by its name, which names its workspaces.
	BotUIDs map[string]string `json:"botUids,omitempty"`
}

// keptObject is one object of origin api: its file form as it was written, which is admitted again
// at the next start, and its generation (DMN-1).
type keptObject struct {
	Source     []byte `json:"source"`
	Generation int64  `json:"generation"`
}

// load reads what the state directory keeps, creating the directory where it is missing. It refuses
// a directory another account may read or that is not the daemon's own (DMN-4).
func (s *service) load() (kept, error) {
	dir := s.opts.StateDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return kept{}, fmt.Errorf("make the state directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return kept{}, fmt.Errorf("read the state directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return kept{}, fmt.Errorf("the state directory %s has mode %v: only the daemon's account may read it", dir, info.Mode().Perm())
	}
	if !ownedByDaemon(info) {
		return kept{}, fmt.Errorf("the state directory %s is not the daemon's account's", dir)
	}
	data, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return kept{}, nil
	}
	if err != nil {
		return kept{}, fmt.Errorf("read the kept place: %w", err)
	}
	var k kept
	if err := json.Unmarshal(data, &k); err != nil {
		return kept{}, fmt.Errorf("read the kept place %s: %w", filepath.Join(dir, stateFile), err)
	}
	return k, nil
}

// saveLocked writes what DMN-4 keeps to the state directory, whole or not at all. s.mu is held.
func (s *service) saveLocked() error {
	k := kept{PlaceID: s.placeID, Objects: []keptObject{}, Stopped: slices.Sorted(maps.Keys(s.stops)), Bindings: []v1alpha1.Binding{}}
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		if o := s.objects[key]; o.origin == v1alpha1.OriginAPI {
			k.Objects = append(k.Objects, keptObject{Source: o.source, Generation: o.value.GetGeneration()})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.bindings)) {
		if b := s.bindings[name]; b.Origin == v1alpha1.OriginAPI {
			b.Origin, b.Revision = "", ""
			k.Bindings = append(k.Bindings, b)
		}
	}
	for name, uid := range s.botUIDs {
		if _, ok := s.objects[v1alpha1.KindBot+"/"+name]; ok {
			if k.BotUIDs == nil {
				k.BotUIDs = map[string]string{}
			}
			k.BotUIDs[name] = uid
		}
	}
	data, err := json.Marshal(k)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotKept, err)
	}
	if err := writeAtomic(s.opts.StateDir, stateFile, data); err != nil {
		return fmt.Errorf("%w: %v", ErrNotKept, err)
	}
	return nil
}

// writeAtomic replaces dir's file name with data, mode 0600, so that a crash leaves the old file or
// the new one whole.
func writeAtomic(dir, name string, data []byte) error {
	temp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// restoreBindingsLocked places the kept bindings of origin api. A binding a file of the bindings
// directory names keeps the file's (BIND-3). It reports whether it dropped one. s.mu is held.
func (s *service) restoreBindingsLocked(bindings []v1alpha1.Binding) bool {
	dropped := false
	for _, b := range bindings {
		if err := checkBinding(b); err != nil {
			s.log.Warn("a kept binding fails BIND-1 and is dropped", "binding", b.Name, "error", err)
			dropped = true
			continue
		}
		if _, present := s.bindings[b.Name]; present {
			s.log.Warn("a binding file takes the place of a kept binding", "binding", b.Name)
			dropped = true
			continue
		}
		b.Origin = v1alpha1.OriginAPI
		s.recordBinding(b)
	}
	return dropped
}

// restoreObjectsLocked admits the kept objects of origin api again, with their generations. An object
// a declaration file names keeps the file's (OBJ-6). It reports whether it dropped one. s.mu is held.
func (s *service) restoreObjectsLocked(objects []keptObject) bool {
	dropped := false
	for _, k := range objects {
		o, err := s.admit(k.Source)
		if err != nil {
			s.log.Warn("a kept object fails admission and is dropped", "error", err)
			dropped = true
			continue
		}
		if _, present := s.objects[o.key()]; present {
			s.log.Warn("a declaration file's object takes the place of a kept object", "object", o.key())
			dropped = true
			continue
		}
		o.origin = v1alpha1.OriginAPI
		o.value.SetGeneration(k.Generation)
		s.objects[o.key()] = o
		s.writeStatus(o)
	}
	return dropped
}

// restoreStoppedLocked sets the kept stop flags of the Bots the place holds. It reports whether it
// dropped one. s.mu is held.
func (s *service) restoreStoppedLocked(names []string) bool {
	dropped := false
	for _, name := range names {
		o, ok := s.objects[v1alpha1.KindBot+"/"+name]
		if !ok {
			dropped = true
			continue
		}
		// A restart completes a pending stop (STOP-10).
		s.stops[name] = stopDone
		s.writeStatus(o)
	}
	return dropped
}
