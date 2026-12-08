package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// The reasons the daemon writes for a Bot its host does not report on (DMN-2), and the one it writes
// for a Bot whose model source, the place's login, is not signed in (STA-2, garam-bot#1449).
const (
	reasonStarting          = "Starting"
	reasonUnresponsive      = "Unresponsive"
	reasonWaitingForGateway = "WaitingForGateway"
)

// stop is how far a Bot's stop has come; a Bot with none is not stopped.
type stop int

const (
	// stopPending waits for the task in hand to end (STOP-6).
	stopPending stop = iota + 1
	// stopDone is the stop flag set (STOP-1).
	stopDone
)

// report is a Bot's latest report from the host child, and when the daemon took it.
type report struct {
	body  hosting.Report
	taken time.Time
}

// Assignment is what the host child runs: every Bot of the place that is not stopped (STOP-3,
// STOP-6, ASSIGN-1, PLACE-1). The channel closes on the next change of the place.
func (s *service) Assignment() (hosting.Assignment, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := hosting.Assignment{Namespace: s.opts.Namespace, PC: s.opts.Kind == v1alpha1.PlacePC, Bots: []hosting.AssignedBot{}}
	for _, key := range slices.Sorted(maps.Keys(s.objects)) {
		o := s.objects[key]
		if o.kind != v1alpha1.KindBot || !s.assignedLocked(o.name) {
			continue
		}
		assigned := hosting.AssignedBot{Bot: fileForm(o), Drain: s.stops[o.name] == stopPending}
		if b, bound := s.bindings[o.owner]; bound {
			b.Origin, b.Revision = "", ""
			assigned.Binding = encoded(b)
		}
		answer.Bots = append(answer.Bots, assigned)
	}
	// The cursor names the content, so it moves exactly when what ASSIGN-1 answers does (ASSIGN-2).
	sum := sha256.Sum256(encoded(answer))
	answer.Cursor = hex.EncodeToString(sum[:16])
	return answer, s.wake
}

// assignedLocked reports whether the host child is assigned the Bot name. s.mu is held.
func (s *service) assignedLocked(name string) bool {
	_, ok := s.objects[v1alpha1.KindBot+"/"+name]
	return ok && s.stops[name] != stopDone
}

// fileForm is the object without its status, which the daemon's own writes change: a part restarts
// when its Bot changes (ASSIGN-3).
func fileForm(o *object) json.RawMessage {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded(o.value), &members); err != nil {
		panic(err)
	}
	delete(members, "status")
	return encoded(members)
}

// encoded is v as JSON, for a value of types that always encode.
func encoded(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// ReportAvailability takes the host instance's report of one Bot (REP-1, DMN-2).
func (s *service) ReportAvailability(instance, name string, body hosting.Report) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.hostedLocked(instance, name); err != nil {
		return err
	}
	s.reports[name] = report{body: body, taken: s.opts.Now()}
	s.refreshLocked(s.objects[v1alpha1.KindBot+"/"+name])
	return nil
}

// ReportTask takes the host instance's report of one Bot's task (ACT-1, TASK-4), completing a
// pending stop where it leaves the Bot with no task in hand (STOP-7, DRAIN-2).
func (s *service) ReportTask(instance, name, id string, body hosting.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.hostedLocked(instance, name); err != nil {
		return err
	}
	a, ok := s.activity[name]
	if !ok {
		a = &activity{ended: map[string]time.Time{}}
		s.activity[name] = a
	}
	if !a.take(id, body, s.clock()) {
		return nil
	}
	if body.Outcome == v1alpha1.OutcomeFailed {
		// The token a subscription Bot uses may have stopped working (LOGIN-2).
		if o, ok := s.objects[v1alpha1.KindBot+"/"+name]; ok {
			if bot, ok := o.value.(*declaration.Bot); ok {
				s.verifyAfterFailedTaskLocked(bot)
			}
		}
	}
	if s.stops[name] == stopPending && !a.busy() {
		s.completeStopLocked(name)
		return nil
	}
	// A change of activity leaves the revision as it was (ACT-7).
	s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
	return nil
}

// hostedLocked refuses a report of another instance than the running host child, or of a Bot it is
// not assigned. s.mu is held.
func (s *service) hostedLocked(instance, name string) error {
	if s.host.State != v1alpha1.HostRunning || s.host.Instance != instance {
		return fmt.Errorf("%w: the instance is not the running host child", ErrNoHost)
	}
	if !s.assignedLocked(name) {
		return fmt.Errorf("%w: the host child is assigned no Bot %s", ErrNotFound, name)
	}
	return nil
}

// Activity is a Bot's activity (ACT-2).
func (s *service) Activity(name string) (v1alpha1.Activity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[v1alpha1.KindBot+"/"+name]; !ok {
		return v1alpha1.Activity{}, fmt.Errorf("%w: no Bot %s", ErrNotFound, name)
	}
	return s.activity[name].view(s.oldestKept()), nil
}

// StopAfterCurrent stops a Bot once it has no task in hand (STOP-5 to STOP-9).
func (s *service) StopAfterCurrent(name string) (v1alpha1.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[v1alpha1.KindBot+"/"+name]
	if !ok {
		return v1alpha1.Entry{}, fmt.Errorf("%w: no Bot %s", ErrNotFound, name)
	}
	if _, held := s.stops[name]; held {
		return s.entry(o), nil
	}
	to := stopDone
	if s.activity[name].busy() {
		to = stopPending
	}
	if err := s.setStopLocked(o, to); err != nil {
		return v1alpha1.Entry{}, err
	}
	return s.entry(o), nil
}

// completeStopLocked sets the stop flag of a Bot whose stop is pending (STOP-7). The kept place
// already holds the Bot as stopped (STOP-10), so there is nothing to save. s.mu is held.
func (s *service) completeStopLocked(name string) {
	s.stops[name] = stopDone
	delete(s.reports, name)
	s.writeStatus(s.objects[v1alpha1.KindBot+"/"+name])
}

// hostEndedLocked is the end of the host child's instance: its reports no longer hold, every task in
// hand is cancelled, and each pending stop completes (REP-3, TASK-5, STOP-7). s.mu is held.
func (s *service) hostEndedLocked() {
	clear(s.reports)
	now := s.clock()
	for name, a := range s.activity {
		if a.cancel(now) {
			s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
		}
	}
	for name, to := range s.stops {
		if to == stopPending {
			s.completeStopLocked(name)
		}
	}
}

// forgetLocked drops what the daemon holds of a Bot that no longer exists (STOP-9, ACT-6). s.mu is
// held.
func (s *service) forgetLocked(name string) {
	delete(s.stops, name)
	delete(s.reports, name)
	delete(s.activity, name)
	// A Bot made again under the same name is another one, with new workspaces (interface 7's WS-1).
	delete(s.botUIDs, name)
}

// ageLocked writes Unresponsive for a Bot whose report is stale (DMN-2) and drops the finished tasks
// past their time (ACT-5). s.mu is held.
func (s *service) ageLocked() {
	for name := range s.reports {
		if o, ok := s.objects[v1alpha1.KindBot+"/"+name]; ok {
			s.refreshLocked(o)
		}
	}
	oldest := s.oldestKept()
	for name, a := range s.activity {
		if a.age(oldest) {
			s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
		}
	}
}

// clock is the time a task is recorded at.
func (s *service) clock() time.Time { return s.opts.Now().UTC().Truncate(time.Second) }

// oldestKept is the earliest end of a finished task the daemon still answers (ACT-5).
func (s *service) oldestKept() time.Time { return s.clock().Add(-v1alpha1.FinishedKept) }

// availableLocked is the Available condition DMN-2 gives a Bot now. s.mu is held.
func (s *service) availableLocked(bot *declaration.Bot) metav1.Condition {
	condition := metav1.Condition{
		Type: v1alpha1.ConditionAvailable, Status: metav1.ConditionFalse, Reason: reasonStarting,
		Message: "the host child has not reported the Bot", ObservedGeneration: bot.Generation,
	}
	latest, reported := s.reports[bot.Name]
	switch {
	case s.stops[bot.Name] == stopDone:
		condition.Reason, condition.Message = v1alpha1.ReasonStopped, "stopped through the daemon's local API"
	case s.hostEnded:
		condition.Reason, condition.Message = v1alpha1.ReasonStopped, "the host child stopped"
		if s.hostReason != "" {
			condition.Reason, condition.Message = s.hostReason, s.host.Message
		}
	case s.loginBlocksLocked(bot):
		condition.Reason, condition.Message = reasonWaitingForGateway, "the place's login for this harness is not signed in"
	case !reported:
	default:
		if latest.body.ObservedGeneration > 0 {
			condition.ObservedGeneration = latest.body.ObservedGeneration
		}
		if s.opts.Now().Sub(latest.taken) > hosting.ReportStale {
			condition.Reason, condition.Message = reasonUnresponsive, "the host child's last report is stale"
			break
		}
		condition.Reason, condition.Message = latest.body.Reason, latest.body.Message
		if latest.body.Available {
			condition.Status = metav1.ConditionTrue
		}
	}
	return condition
}

// ConditionEgressNarrowed is the Bot condition the daemon writes, False, for a Bot that declares
// permissions.egress and has a workspace from its provider where the network is on: the workspace
// reaches the public internet, and not only the hosts the Bot names.
const ConditionEgressNarrowed = "EgressNarrowed"

// reasonHostsNotEnforced is ConditionEgressNarrowed's reason: the container provider enforces no
// rule by host.
const reasonHostsNotEnforced = "HostsNotEnforced"

// egressLocked is the condition of a Bot's declared egress, and whether the daemon writes it: only a
// Bot that declares egress where the network is on and has a workspace from the daemon's provider
// has the workspace wider than it declared. s.mu is held.
func (s *service) egressLocked(bot *declaration.Bot) (metav1.Condition, bool) {
	if !s.opts.WorkspaceNetwork || len(bot.Spec.Permissions.Egress) == 0 || !s.hasWorkspaceLocked(bot) {
		return metav1.Condition{}, false
	}
	return metav1.Condition{
		Type: ConditionEgressNarrowed, Status: metav1.ConditionFalse, Reason: reasonHostsNotEnforced,
		Message: "the container provider cannot narrow to the declared hosts: the workspace reaches the public internet, " +
			"but no private, link-local or host address",
		ObservedGeneration: bot.Generation,
	}, true
}

// hasWorkspaceLocked reports whether the daemon gives the Bot a workspace: the harness has an image,
// and the first attachment, the one the driver drives, is a template of the Bot lifetime whose class
// the linked provider serves. s.mu is held.
func (s *service) hasWorkspaceLocked(bot *declaration.Bot) bool {
	if _, ok := s.opts.WorkspaceImages[bot.Spec.Agent.Harness]; !ok {
		return false
	}
	if len(bot.Spec.Workspaces) == 0 {
		return false
	}
	template := bot.Spec.Workspaces[0].Template
	if template == nil || template.Lifetime != declaration.LifetimeBot {
		return false
	}
	o, ok := s.objects[v1alpha1.KindWorkspaceClass+"/"+template.Class]
	if !ok {
		return false
	}
	class, ok := o.value.(*declaration.WorkspaceClass)
	return ok && class.Spec.Provider == s.opts.WorkspaceProviderName
}

// refreshLocked writes a Bot's status where its Available condition is no longer what it holds, so a
// repeated report moves no revision. s.mu is held.
func (s *service) refreshLocked(o *object) {
	bot, ok := o.value.(*declaration.Bot)
	if !ok {
		return
	}
	next := s.availableLocked(bot)
	held := meta.FindStatusCondition(bot.Status.Conditions, next.Type)
	if held != nil && held.Status == next.Status && held.Reason == next.Reason &&
		held.Message == next.Message && held.ObservedGeneration == next.ObservedGeneration {
		return
	}
	s.writeStatus(o)
}
