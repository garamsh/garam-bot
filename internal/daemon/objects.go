package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/manifest"
)

func validKind(kind string) bool { return slices.Contains(v1alpha1.Kinds, kind) }

func (s *service) Objects(kind string) ([]v1alpha1.Entry, error) {
	if kind != "" && !validKind(kind) {
		return nil, fmt.Errorf("%w: %s is not a kind of interface 1", ErrNotFound, kind)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entriesLocked(kind), nil
}

func (s *service) Object(kind, name string) (v1alpha1.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[kind+"/"+name]
	if !ok {
		return v1alpha1.Entry{}, fmt.Errorf("%w: no object %s/%s", ErrNotFound, kind, name)
	}
	return s.entry(o), nil
}

// entry is an object's answer (OBJ-1). s.mu is held.
func (s *service) entry(o *object) v1alpha1.Entry {
	value, err := json.Marshal(o.value)
	if err != nil {
		// An object manifest.Parse returned always encodes.
		panic(err)
	}
	entry := v1alpha1.Entry{Object: value, Origin: o.origin, Owner: o.owner, Revision: o.revision}
	if o.kind == v1alpha1.KindBot {
		activity := s.activity[o.name].view(s.oldestKept())
		entry.Stopped, entry.Stopping, entry.Activity = s.stops[o.name] == stopDone, s.stops[o.name] == stopPending, &activity
		if bot, ok := o.value.(*declaration.Bot); ok {
			entry.AuthKind = s.authKindLocked(bot)
		}
	}
	return entry
}

// entriesLocked answers the objects of kind, or of every kind where kind is empty, sorted by kind and
// then name. s.mu is held.
func (s *service) entriesLocked(kind string) []v1alpha1.Entry {
	entries := []v1alpha1.Entry{}
	for _, k := range slices.Sorted(maps.Keys(s.objects)) {
		if o := s.objects[k]; kind == "" || o.kind == kind {
			entries = append(entries, s.entry(o))
		}
	}
	return entries
}

// admit parses data as one object of interface 1 for the place (OBJ-3, OBJ-4). s.mu is held.
func (s *service) admit(data []byte) (*object, error) {
	var head struct {
		Metadata struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}
	// A body that is not JSON is manifest.Parse's to refuse, so this read's failure is not one.
	_ = json.Unmarshal(data, &head)
	if ns := head.Metadata.Namespace; ns != "" && ns != s.opts.Namespace {
		return nil, fmt.Errorf("%w: the place's namespace is %s, not %s", ErrNamespaceMismatch, s.opts.Namespace, ns)
	}
	value, err := manifest.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidObject, err)
	}
	owner := value.GetLabels()[declaration.LabelManagedBy]
	if owner == "" {
		owner = v1alpha1.OwnerCluster
	}
	if _, bound := s.bindings[owner]; owner != v1alpha1.OwnerCluster && !bound {
		return nil, fmt.Errorf("%w: no binding is named %s", ErrUnknownBinding, owner)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var whole struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(encoded, &whole); err != nil {
		return nil, err
	}
	value.SetNamespace(s.opts.Namespace)
	return &object{
		kind: value.GetObjectKind().GroupVersionKind().Kind, name: value.GetName(), value: value,
		spec: whole.Spec, source: data, owner: owner,
	}, nil
}

// put puts o at its key in the place of old, which may be nil, carrying old's generation on and
// incrementing it where the spec changed (DMN-1). s.mu is held.
func (s *service) put(o, old *object) {
	generation := int64(1)
	if old != nil {
		generation = old.value.GetGeneration()
		if !bytes.Equal(old.spec, o.spec) {
			generation++
		}
	}
	o.value.SetGeneration(generation)
	s.objects[o.key()] = o
}

// restore puts old back at key, or removes key where old is nil. s.mu is held.
func (s *service) restore(key string, old *object) {
	if old == nil {
		delete(s.objects, key)
		return
	}
	s.objects[key] = old
}

// writeStatus writes o's status and records the change. A Bot's Available condition is the one DMN-2
// gives it. Each condition carries a generation (DMN-1). s.mu is held.
func (s *service) writeStatus(o *object) {
	if bot, ok := o.value.(*declaration.Bot); ok {
		meta.SetStatusCondition(&bot.Status.Conditions, s.availableLocked(bot))
		if condition, narrow := s.egressConditionLocked(bot); narrow {
			meta.SetStatusCondition(&bot.Status.Conditions, condition)
		} else {
			meta.RemoveStatusCondition(&bot.Status.Conditions, ConditionEgressNarrowed)
		}
		bot.Status.ObservedGeneration = bot.Generation
	}
	s.changed(v1alpha1.ChangeObject, o.key())
	o.revision = s.position()
}

// check holds OBJ-7 against what is stored at a key, present or not.
func (p Precondition) check(revision string, present bool) error {
	if p.IfMatch != "" && (!present || p.IfMatch != revision) {
		return fmt.Errorf("%w: the revision is not %s", ErrPreconditionFailed, p.IfMatch)
	}
	if p.IfNoneMatch && present {
		return fmt.Errorf("%w: it exists", ErrPreconditionFailed)
	}
	return nil
}

func (s *service) PutObject(kind, name string, body []byte, pre Precondition) (v1alpha1.Entry, bool, error) {
	if !validKind(kind) {
		return v1alpha1.Entry{}, false, fmt.Errorf("%w: %s is not a kind of interface 1", ErrNotFound, kind)
	}
	if kind == v1alpha1.KindBot {
		// Resolve the Bot's declared egress before the lock, so writeStatus does not reach the
		// network with the service locked (NET-1).
		s.prepareEgress(name, body)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.admit(body)
	if err != nil {
		return v1alpha1.Entry{}, false, err
	}
	if o.kind != kind || o.name != name {
		return v1alpha1.Entry{}, false, fmt.Errorf("%w: the body is %s/%s, not %s/%s", ErrInvalidRequest, o.kind, o.name, kind, name)
	}
	old, present := s.objects[o.key()]
	revision := ""
	if present {
		switch {
		case old.origin == v1alpha1.OriginFile:
			return v1alpha1.Entry{}, false, fmt.Errorf("%w: the object is read from a file", ErrReadOnly)
		case old.owner != o.owner:
			return v1alpha1.Entry{}, false, fmt.Errorf("%w: the object is %s's, not %s's", ErrOwnerConflict, old.owner, o.owner)
		}
		revision = old.revision
	}
	if err := pre.check(revision, present); err != nil {
		return v1alpha1.Entry{}, false, err
	}
	o.origin = v1alpha1.OriginAPI
	s.put(o, old)
	if err := s.saveLocked(); err != nil {
		s.restore(o.key(), old)
		return v1alpha1.Entry{}, false, err
	}
	s.writeStatus(o)
	return s.entry(o), !present, nil
}

func (s *service) DeleteObject(kind, name, owner string, pre Precondition) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := kind + "/" + name
	o, present := s.objects[key]
	switch {
	case !present:
		return fmt.Errorf("%w: no object %s", ErrNotFound, key)
	case o.origin == v1alpha1.OriginFile:
		return fmt.Errorf("%w: the object is read from a file", ErrReadOnly)
	case owner != "" && owner != o.owner:
		return fmt.Errorf("%w: the object is %s's", ErrOwnerConflict, o.owner)
	}
	if err := pre.check(o.revision, true); err != nil {
		return err
	}
	was, held := s.stops[name]
	delete(s.objects, key)
	if kind == v1alpha1.KindBot {
		delete(s.stops, name)
	}
	if err := s.saveLocked(); err != nil {
		s.objects[key] = o
		if held {
			s.stops[name] = was
		}
		return err
	}
	if kind == v1alpha1.KindBot {
		s.forgetLocked(name)
	}
	s.changed(v1alpha1.ChangeObject, key)
	return nil
}

func (s *service) SetStopped(name string, stopped bool) (v1alpha1.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[v1alpha1.KindBot+"/"+name]
	if !ok {
		return v1alpha1.Entry{}, fmt.Errorf("%w: no Bot %s", ErrNotFound, name)
	}
	// A start ends a pending stop (STOP-8), and a stop now ends one by completing it (STOP-5).
	var to stop
	if stopped {
		to = stopDone
	}
	if s.stops[name] != to {
		if err := s.setStopLocked(o, to); err != nil {
			return v1alpha1.Entry{}, err
		}
	}
	return s.entry(o), nil
}

// setStopLocked moves a Bot's stop to to, none where zero, keeping it before anything acts on it. A
// Bot that stops has its task in hand cancelled (TASK-5), and one whose assignment changes is not yet
// reported. s.mu is held.
func (s *service) setStopLocked(o *object, to stop) error {
	was := s.stops[o.name]
	put := func(v stop) {
		if v == 0 {
			delete(s.stops, o.name)
			return
		}
		s.stops[o.name] = v
	}
	put(to)
	if err := s.saveLocked(); err != nil {
		put(was)
		return err
	}
	if to == stopDone || was == stopDone {
		delete(s.reports, o.name)
	}
	if a := s.activity[o.name]; to == stopDone && a != nil {
		a.cancel(s.clock())
	}
	s.writeStatus(o)
	return nil
}
