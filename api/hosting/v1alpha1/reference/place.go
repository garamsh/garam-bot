package reference

import (
	"crypto/rand"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	v1alpha1 "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// The limit of each host instance (LIMIT-1).
const (
	instanceBurst = 30
	instanceEvery = time.Second
)

// assigned is one Bot the place assigned to a host instance.
type assigned struct {
	bot, binding json.RawMessage
}

// report is a bot's latest report and when the place took it, by its clock.
type report struct {
	body  v1alpha1.Report
	taken time.Time
}

// instance is a workload instance: a host's, one that ended, or a workload that is no host.
type instance struct {
	id, container string
	// namespace is the host's namespace, empty for a workload that is no host.
	namespace string
	running   bool
	bots      map[string]assigned
	// version counts the changes of the instance's assignment, and names its cursor.
	version int
	// changed is closed on each change of the assignment, and made again.
	changed chan struct{}
	reports map[string]report
}

// key names the instance with its container, so a restart is a new instance (PIN-1).
func (i *instance) key() string { return i.id + "/" + i.container }

func (i *instance) cursor() string { return strconv.Itoa(i.version) }

// change moves the assignment's cursor and wakes every held assignment (ASSIGN-2). The caller holds mu.
func (i *instance) change() {
	i.version++
	close(i.changed)
	i.changed = make(chan struct{})
}

// assignment is the instance's assignment, its Bots in name order. The caller holds mu.
func (i *instance) assignment() v1alpha1.Assignment {
	answer := v1alpha1.Assignment{Cursor: i.cursor(), Namespace: i.namespace, Bots: []v1alpha1.AssignedBot{}}
	for _, name := range slices.Sorted(maps.Keys(i.bots)) {
		a := i.bots[name]
		answer.Bots = append(answer.Bots, v1alpha1.AssignedBot{Bot: a.bot, Binding: a.binding})
	}
	return answer
}

// place is everything the reference holds, behind one lock.
type place struct {
	mu         sync.Mutex
	instances  map[string]*instance
	pins       map[string]string
	proofs     map[string]time.Time
	instLimits map[string]*rate.Limiter
	// offset moves the place's clock, which times proofs (PROOF-1) and the age of reports (REP-3).
	offset time.Duration
	// trust is the root each binding names for its controller.
	trust string
}

func newPlace(trust string) *place {
	return &place{
		instances: map[string]*instance{}, pins: map[string]string{}, proofs: map[string]time.Time{},
		instLimits: map[string]*rate.Limiter{}, trust: trust,
	}
}

func newID() string { return rand.Text()[:12] }

// clock is the place's clock. The caller holds mu.
func (p *place) clock() time.Time { return time.Now().Add(p.offset) }

// limiter answers the instance's limiter, made where none is held. The caller holds mu.
func (p *place) limiter(id string) *rate.Limiter {
	l, ok := p.instLimits[id]
	if !ok {
		l = rate.NewLimiter(rate.Every(instanceEvery), instanceBurst)
		p.instLimits[id] = l
	}
	return l
}
