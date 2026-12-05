package daemon

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

func (s *service) Workspaces() []v1alpha1.Workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspacesLocked()
}

func (s *service) workspacesLocked() []v1alpha1.Workspace {
	items := []v1alpha1.Workspace{}
	for _, name := range slices.Sorted(maps.Keys(s.workspaces)) {
		items = append(items, s.workspaces[name])
	}
	return items
}

func (s *service) Workspace(name string) (v1alpha1.Workspace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, ok := s.workspaces[name]
	if !ok {
		return v1alpha1.Workspace{}, fmt.Errorf("%w: no workspace %s", ErrNotFound, name)
	}
	return ws, nil
}

func (s *service) PutWorkspace(ws v1alpha1.Workspace) error {
	if len(validation.IsDNS1123Label(ws.Name)) > 0 || ws.Phase == "" {
		return errors.New("a workspace needs a DNS label as its name, and a phase")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.workspaces[ws.Name]; ok && held == ws {
		return nil
	}
	s.workspaces[ws.Name] = ws
	s.changed(v1alpha1.ChangeWorkspace, ws.Name)
	return nil
}

func (s *service) RemoveWorkspace(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[name]; ok {
		delete(s.workspaces, name)
		s.changed(v1alpha1.ChangeWorkspace, name)
	}
}
