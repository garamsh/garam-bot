package mvmdworkspace

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

const (
	// specAnnotation holds the spec as created, env values included, which the Machine answers in
	// every state and mvmd never reads.
	specAnnotation = "garam-bot.garam.sh/spec"
	// annotationLimit is mvmd's bound on a Machine's annotations, keys and values in bytes.
	annotationLimit = 16 << 10
	dataSuffix      = ".data"
)

// A Machine and a snapshot are "<place>.<name>", and the data disk "<place>.<name>.data", which no
// Machine's root disk ("<id>-root") can be: neither a place nor a name holds a dot.
func (p *Provider) id(name v1alpha1.Name) string     { return p.cfg.Place + "." + string(name) }
func (p *Provider) diskID(name v1alpha1.Name) string { return p.id(name) + dataSuffix }

// nameOf returns the name an id of this place holds.
func (p *Provider) nameOf(id string) (v1alpha1.Name, bool) {
	rest, found := strings.CutPrefix(id, p.cfg.Place+".")
	if !found {
		return "", false
	}
	name, err := v1alpha1.ParseName(rest)

	return name, err == nil
}

// text refuses a string that mvmd's strings cannot carry: gRPC fails a call on one that is not
// UTF-8 before it reaches mvmd.
func text(what, s string) error {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return fmt.Errorf("%w: %s is not UTF-8 without NUL", v1alpha1.ErrInvalid, what)
	}

	return nil
}

// annotationsOf records spec as a Machine's annotations.
func annotationsOf(spec v1alpha1.Spec) (map[string]string, error) {
	// JSON would replace bytes that are not UTF-8 and so record another spec than the caller's.
	if err := text("the image", spec.Image); err != nil {
		return nil, err
	}
	for name, value := range spec.Env {
		if err := text("an env name", name); err != nil {
			return nil, err
		}
		if err := text("the value of env "+name, value); err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("encode the spec: %w", err)
	}
	if size := len(specAnnotation) + len(encoded); size > annotationLimit {
		return nil, fmt.Errorf("%w: the spec takes %d bytes of a Machine's %d of annotations", v1alpha1.ErrInvalid, size, annotationLimit)
	}

	return map[string]string{specAnnotation: string(encoded)}, nil
}

// specOf reads the spec a Machine records. A Machine with none is not this provider's.
func specOf(m *mvmd.Machine) (v1alpha1.Spec, bool, error) {
	encoded, found := m.GetAnnotations()[specAnnotation]
	if !found {
		return v1alpha1.Spec{}, false, nil
	}
	var spec v1alpha1.Spec
	if err := json.Unmarshal([]byte(encoded), &spec); err != nil {
		return v1alpha1.Spec{}, false, fmt.Errorf("decode the spec Machine %s records: %w", m.GetId(), err)
	}

	return spec, true, nil
}

// workspaceOf reads a workspace from its Machine, and answers its env as Redacted.
func workspaceOf(name v1alpha1.Name, spec v1alpha1.Spec, m *mvmd.Machine) v1alpha1.Workspace {
	var redacted map[string]string
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		if redacted == nil {
			redacted = make(map[string]string, len(spec.Env))
		}
		redacted[k] = v1alpha1.Redacted
	}
	spec.Env = redacted

	return v1alpha1.Workspace{Name: name, Spec: spec, Status: statusOf(m)}
}

func statusOf(m *mvmd.Machine) v1alpha1.Status {
	reason := m.GetLastFailureReason()
	switch m.GetState() {
	case mvmd.MachineState_MACHINE_STATE_RUNNING:
		return v1alpha1.Status{Phase: v1alpha1.PhaseRunning}
	case mvmd.MachineState_MACHINE_STATE_CREATED:
		return v1alpha1.Status{Phase: v1alpha1.PhasePending, Reason: "not started"}
	case mvmd.MachineState_MACHINE_STATE_STOPPED:
		if reason != "" {
			return v1alpha1.Status{Phase: v1alpha1.PhaseFailed, Reason: reason}
		}

		return v1alpha1.Status{Phase: v1alpha1.PhaseStopped}
	case mvmd.MachineState_MACHINE_STATE_FAULTED:
		return v1alpha1.Status{Phase: v1alpha1.PhaseFailed, Reason: "faulted: " + reason}
	case mvmd.MachineState_MACHINE_STATE_PAUSED:
		return v1alpha1.Status{Phase: v1alpha1.PhaseUnknown, Reason: "the Machine is paused"}
	}

	return v1alpha1.Status{Phase: v1alpha1.PhaseUnknown, Reason: fmt.Sprintf("Machine state %s", m.GetState())}
}

// translate maps the outcome kind of a failed call to the interface's sentinels. NOT_FOUND names a
// different thing on each call, so a caller that expects it reads it first.
func translate(op string, err error) error {
	var sentinel error
	switch mvmd.KindOf(err) {
	case mvmd.OutcomeKind_OUTCOME_KIND_REJECTED:
		sentinel = v1alpha1.ErrInvalid
	case mvmd.OutcomeKind_OUTCOME_KIND_UNSUPPORTED:
		sentinel = v1alpha1.ErrUnsupported
	case mvmd.OutcomeKind_OUTCOME_KIND_CONFLICT:
		sentinel = v1alpha1.ErrConflict
	default:
		return fmt.Errorf("%s: %v", op, err)
	}

	return fmt.Errorf("%w: %s: %v", sentinel, op, err)
}

func notFound(err error) bool { return mvmd.KindOf(err) == mvmd.OutcomeKind_OUTCOME_KIND_NOT_FOUND }
