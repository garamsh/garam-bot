package daemon

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

const (
	// registrationLife is how long a registration stays Pending (REG-3), and registrationKept how
	// long one in a final state is kept (REG-6).
	registrationLife = time.Hour
	registrationKept = 24 * time.Hour
	// maxToken bounds a registration's token (REG-1).
	maxToken = 4096
)

// registration is one registration and, while it is Pending, its token. Registrations live in memory
// alone (REG-2, REG-6).
type registration struct {
	v1alpha1.Registration
	token string
}

// ageRegistrationsLocked expires a Pending registration past its life (REG-3) and removes one kept
// past its final state's time (REG-6). s.mu is held.
func (s *service) ageRegistrationsLocked() {
	now := s.opts.Now()
	for id, reg := range s.registrations {
		switch reg.State {
		case v1alpha1.RegistrationPending:
			if now.Sub(reg.CreatedAt) > registrationLife {
				reg.State, reg.token, reg.UpdatedAt = v1alpha1.RegistrationExpired, "", now.UTC()
				s.changed(v1alpha1.ChangeRegistration, id)
			}
		case v1alpha1.RegistrationClaimed:
		default:
			if now.Sub(reg.UpdatedAt) > registrationKept {
				delete(s.registrations, id)
				s.changed(v1alpha1.ChangeRegistration, id)
			}
		}
	}
}

func (s *service) Registrations() []v1alpha1.Registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registrationsLocked()
}

func (s *service) registrationsLocked() []v1alpha1.Registration {
	s.ageRegistrationsLocked()
	items := []v1alpha1.Registration{}
	for _, id := range slices.Sorted(maps.Keys(s.registrations)) {
		items = append(items, s.registrations[id].Registration)
	}
	return items
}

func (s *service) Registration(id string) (v1alpha1.Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrationsLocked()
	reg, ok := s.registrations[id]
	if !ok {
		return v1alpha1.Registration{}, fmt.Errorf("%w: no registration %s", ErrNotFound, id)
	}
	return reg.Registration, nil
}

func (s *service) CreateRegistration(create v1alpha1.NewRegistration) (v1alpha1.Registration, error) {
	if len(validation.IsDNS1123Label(create.Controller)) > 0 || create.Token == "" || len(create.Token) > maxToken {
		return v1alpha1.Registration{}, fmt.Errorf("%w: a registration names a controller by a DNS label, and a token of 1 to 4096 bytes", ErrInvalidRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now().UTC()
	reg := &registration{token: create.Token, Registration: v1alpha1.Registration{
		ID: newUUID(), Controller: create.Controller, State: v1alpha1.RegistrationPending, CreatedAt: now, UpdatedAt: now,
	}}
	s.registrations[reg.ID] = reg
	s.changed(v1alpha1.ChangeRegistration, reg.ID)
	return reg.Registration, nil
}

func (s *service) Claim(id string) (v1alpha1.Claimed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrationsLocked()
	reg, ok := s.registrations[id]
	switch {
	case !ok:
		return v1alpha1.Claimed{}, fmt.Errorf("%w: no registration %s", ErrNotFound, id)
	case reg.State != v1alpha1.RegistrationPending:
		return v1alpha1.Claimed{}, fmt.Errorf("%w: the registration is %s", ErrAlreadyClaimed, reg.State)
	}
	token := reg.token
	reg.token, reg.State, reg.UpdatedAt = "", v1alpha1.RegistrationClaimed, s.opts.Now().UTC()
	s.changed(v1alpha1.ChangeRegistration, reg.ID)
	return v1alpha1.Claimed{Token: token}, nil
}

func (s *service) Report(id string, report v1alpha1.Report) (v1alpha1.Registration, error) {
	if report.State != v1alpha1.RegistrationRegistered && report.State != v1alpha1.RegistrationFailed {
		return v1alpha1.Registration{}, fmt.Errorf("%w: a report's state is Registered or Failed", ErrInvalidRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ageRegistrationsLocked()
	reg, ok := s.registrations[id]
	switch {
	case !ok:
		return v1alpha1.Registration{}, fmt.Errorf("%w: no registration %s", ErrNotFound, id)
	case reg.State != v1alpha1.RegistrationClaimed:
		return v1alpha1.Registration{}, fmt.Errorf("%w: the registration is %s", ErrAlreadyClaimed, reg.State)
	}
	reg.State, reg.Message, reg.UpdatedAt = report.State, report.Message, s.opts.Now().UTC()
	s.changed(v1alpha1.ChangeRegistration, reg.ID)
	return reg.Registration, nil
}
