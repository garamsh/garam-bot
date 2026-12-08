package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

const (
	// maxWaiters bounds the changes requests held at once (WATCH-7).
	maxWaiters = 64
	// deletionsKept is how long the feed keeps a deleted resource's change, and so the least time a
	// cursor is held (WATCH-5).
	deletionsKept = 10 * time.Minute
)

func (s *service) State(owner bool) v1alpha1.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	registrations := s.registrationsLocked()
	logins := []v1alpha1.Login{}
	if owner {
		s.ageLoginsLocked()
		for _, name := range slices.Sorted(maps.Keys(s.logins)) {
			logins = append(logins, s.logins[name].Login)
		}
	}
	return v1alpha1.State{
		Place: s.placeLocked(), Objects: s.entriesLocked(""), Workspaces: s.workspacesLocked(),
		Bindings: s.bindingsLocked(), Registrations: registrations, Logins: logins, Cursor: s.position(),
	}
}

// valueLocked is a resource's value as state answers it, and false where it is deleted. s.mu is held.
func (s *service) valueLocked(k changeKey) (any, bool) {
	switch k.typ {
	case v1alpha1.ChangePlace:
		return s.placeLocked(), true
	case v1alpha1.ChangeObject:
		o, ok := s.objects[k.key]
		if !ok {
			return nil, false
		}
		return s.entry(o), true
	case v1alpha1.ChangeWorkspace:
		ws, ok := s.workspaces[k.key]
		return ws, ok
	case v1alpha1.ChangeBinding:
		b, ok := s.bindings[k.key]
		return b, ok
	case v1alpha1.ChangeLogin:
		l, ok := s.logins[k.key]
		if !ok {
			return nil, false
		}
		return l.Login, true
	default:
		reg, ok := s.registrations[k.key]
		if !ok {
			return nil, false
		}
		return reg.Registration, true
	}
}

// purgeChangesLocked forgets the changes of resources deleted more than deletionsKept ago. A cursor
// from before one of them no longer sees every change after it, so it expires. s.mu is held.
func (s *service) purgeChangesLocked() {
	now := s.opts.Now()
	for k, mark := range s.changes {
		if _, present := s.valueLocked(k); !present && now.Sub(mark.at) > deletionsKept {
			delete(s.changes, k)
			s.purged = max(s.purged, mark.seq)
		}
	}
}

// changesAfterLocked are the changes after seq, coalesced, in the order they were last made. s.mu is
// held.
func (s *service) changesAfterLocked(seq uint64, owner bool) []v1alpha1.Change {
	var changes []v1alpha1.Change
	for _, k := range slices.SortedFunc(maps.Keys(s.changes), func(a, b changeKey) int {
		return cmp.Compare(s.changes[a].seq, s.changes[b].seq)
	}) {
		if s.changes[k].seq <= seq {
			continue
		}
		if k.typ == v1alpha1.ChangeLogin && !owner {
			continue
		}
		change := v1alpha1.Change{Type: k.typ, Key: k.key}
		if value, ok := s.valueLocked(k); ok {
			encoded, err := json.Marshal(value)
			if err != nil {
				// Every value of the feed is a wire type of v1alpha1, which always encodes.
				panic(err)
			}
			change.Value = encoded
		} else {
			change.Deleted = true
		}
		changes = append(changes, change)
	}
	return changes
}

func (s *service) Changes(ctx context.Context, after string, wait time.Duration, owner bool) (v1alpha1.Changes, error) {
	boot, position, found := strings.Cut(after, ".")
	seq, err := strconv.ParseUint(position, 10, 64)
	if !found || err != nil {
		return v1alpha1.Changes{}, fmt.Errorf("%w: after is a cursor an answer gave", ErrInvalidRequest)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	s.mu.Lock()
	if s.waiters >= maxWaiters {
		s.mu.Unlock()
		return v1alpha1.Changes{}, fmt.Errorf("%w: %d changes requests are held", ErrTooManyRequests, maxWaiters)
	}
	s.waiters++
	defer func() {
		s.mu.Lock()
		s.waiters--
		s.mu.Unlock()
	}()
	for {
		s.ageRegistrationsLocked()
		s.purgeChangesLocked()
		if boot != s.boot || seq > s.seq || seq < s.purged {
			s.mu.Unlock()
			return v1alpha1.Changes{}, fmt.Errorf("%w: the cursor is of another start of the daemon, or older than the feed", ErrCursorExpired)
		}
		cursor := s.position()
		if changes := s.changesAfterLocked(seq, owner); len(changes) > 0 {
			s.mu.Unlock()
			return v1alpha1.Changes{Cursor: cursor, Changes: changes}, nil
		}
		wake := s.wake
		s.mu.Unlock()
		select {
		case <-wake:
		case <-deadline.C:
			return v1alpha1.Changes{Cursor: cursor, Changes: []v1alpha1.Change{}}, nil
		case <-ctx.Done():
			return v1alpha1.Changes{}, ctx.Err()
		}
		s.mu.Lock()
	}
}
