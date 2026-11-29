package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"

	"github.com/go-jose/go-jose/v4"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// checkBinding holds BIND-1's members.
func checkBinding(b v1alpha1.Binding) error {
	if len(validation.IsDNS1123Label(b.Name)) > 0 || b.Name == v1alpha1.OwnerCluster {
		return fmt.Errorf("%w: a binding's name is a DNS label and not %q", ErrInvalidRequest, v1alpha1.OwnerCluster)
	}
	if b.BotTokenURL == "" || b.Trust == "" {
		return fmt.Errorf("%w: a binding names botTokenUrl and trust", ErrInvalidRequest)
	}
	for _, raw := range []string{b.BotTokenURL, b.MessageSourceURL, b.ToolBrokerURL} {
		if u, err := url.Parse(raw); raw != "" && (err != nil || !u.IsAbs()) {
			return fmt.Errorf("%w: %q is not an absolute URL", ErrInvalidRequest, raw)
		}
	}
	if len(b.MessageJWKS) > 0 {
		var set jose.JSONWebKeySet
		if err := json.Unmarshal(b.MessageJWKS, &set); err != nil {
			return fmt.Errorf("%w: messageJwks is not a JWKS: %v", ErrInvalidRequest, err)
		}
	}
	return nil
}

func (s *service) Bindings() []v1alpha1.Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bindingsLocked()
}

func (s *service) bindingsLocked() []v1alpha1.Binding {
	items := []v1alpha1.Binding{}
	for _, name := range slices.Sorted(maps.Keys(s.bindings)) {
		items = append(items, s.bindings[name])
	}
	return items
}

func (s *service) Binding(name string) (v1alpha1.Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bindings[name]
	if !ok {
		return v1alpha1.Binding{}, fmt.Errorf("%w: no binding %s", ErrNotFound, name)
	}
	return b, nil
}

func (s *service) PutBinding(name string, b v1alpha1.Binding, pre Precondition) (v1alpha1.Binding, bool, error) {
	if err := checkBinding(b); err != nil {
		return v1alpha1.Binding{}, false, err
	}
	if b.Name != name {
		return v1alpha1.Binding{}, false, fmt.Errorf("%w: the body names %s", ErrInvalidRequest, b.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, present := s.bindings[name]
	if present && old.Origin == v1alpha1.OriginFile {
		return v1alpha1.Binding{}, false, fmt.Errorf("%w: the binding is the daemon's configuration's", ErrReadOnly)
	}
	if err := pre.check(old.Revision, present); err != nil {
		return v1alpha1.Binding{}, false, err
	}
	b.Origin = v1alpha1.OriginAPI
	s.bindings[name] = b
	if err := s.saveLocked(); err != nil {
		s.restoreBinding(name, old, present)
		return v1alpha1.Binding{}, false, err
	}
	s.recordBinding(b)
	return s.bindings[name], !present, nil
}

// recordBinding stores b and records the change, giving b its revision. s.mu is held.
func (s *service) recordBinding(b v1alpha1.Binding) {
	s.changed(v1alpha1.ChangeBinding, b.Name)
	b.Revision = s.position()
	s.bindings[b.Name] = b
	// An object of the declarations directory may name the binding as its owner, so the directory is
	// admitted again.
	s.scanned.declarations = nil
}

// restoreBinding puts old back at name, or removes name where it was not present. s.mu is held.
func (s *service) restoreBinding(name string, old v1alpha1.Binding, present bool) {
	if present {
		s.bindings[name] = old
		return
	}
	delete(s.bindings, name)
}

func (s *service) DeleteBinding(name string, pre Precondition) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, present := s.bindings[name]
	switch {
	case !present:
		return fmt.Errorf("%w: no binding %s", ErrNotFound, name)
	case b.Origin == v1alpha1.OriginFile:
		return fmt.Errorf("%w: the binding is the daemon's configuration's", ErrReadOnly)
	case s.owns(name):
		return fmt.Errorf("%w: an object names %s as its owner", ErrOwnerConflict, name)
	}
	if err := pre.check(b.Revision, true); err != nil {
		return err
	}
	delete(s.bindings, name)
	if err := s.saveLocked(); err != nil {
		s.bindings[name] = b
		return err
	}
	s.changed(v1alpha1.ChangeBinding, name)
	return nil
}

// owns reports whether an object names binding as its owner. s.mu is held.
func (s *service) owns(binding string) bool {
	for _, o := range s.objects {
		if o.owner == binding {
			return true
		}
	}
	return false
}
