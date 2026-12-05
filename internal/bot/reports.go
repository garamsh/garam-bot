package bot

import (
	"context"
	"sync"
	"time"

	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

const (
	// reportAgain is how long after a report was taken it is sent again unchanged, early enough that
	// one failed attempt still leaves it within REP-2's ReportEvery.
	reportAgain = hosting.ReportEvery * 2 / 3
	// flushTimeout is how long a stopping host spends sending the task reports still queued. A place
	// records the task in hand as cancelled when the host ends (TASK-5), so none is waited on longer.
	flushTimeout = 5 * time.Second
)

// reports sends interface 9's reports of every bot the host was assigned, each bot's on its own.
type reports struct {
	client  *hostingClient
	options Options
	ctx     context.Context
	cancel  context.CancelFunc
	// taskSenders end once nothing is queued, availabilitySenders once ctx ends.
	taskSenders, availabilitySenders sync.WaitGroup

	mu      sync.Mutex
	members map[string]*member
}

func newReports(ctx context.Context, client *hostingClient, o Options) *reports {
	// The senders outlive ctx, so a stopping host's last task reports are still sent.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	return &reports{client: client, options: o, ctx: ctx, cancel: cancel, members: map[string]*member{}}
}

// member is one bot's reports and its drain flag, kept across the restarts of its part and for the
// life of the host, so a bot's task reports stay in one order (TASK-3). It is a TaskReporter, and
// none of what a part calls blocks.
type member struct {
	name  string
	drain *Drain

	mu sync.Mutex
	// latest is the availability to report, nil while the bot is not assigned.
	latest *hosting.Report
	tasks  []taskReport
	// task and summary are the task in hand.
	task, summary string
	closing       bool

	availability chan struct{}
	queued       chan struct{}
}

type taskReport struct {
	id   string
	task hosting.Task
}

// member answers the bot name's, starting its senders the first time.
func (r *reports) member(name string) *member {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.members[name]; ok {
		return m
	}
	m := &member{name: name, drain: &Drain{}, availability: make(chan struct{}, 1), queued: make(chan struct{}, 1)}
	r.members[name] = m
	r.taskSenders.Add(1)
	go func() {
		defer r.taskSenders.Done()
		r.sendTasks(m)
	}()
	r.availabilitySenders.Add(1)
	go func() {
		defer r.availabilitySenders.Done()
		r.sendAvailability(m)
	}()
	return m
}

// close sends the task reports still queued, for flushTimeout at most, and ends the senders.
func (r *reports) close() {
	r.mu.Lock()
	for _, m := range r.members {
		m.mu.Lock()
		m.closing, m.latest = true, nil
		m.mu.Unlock()
		signal(m.queued)
	}
	r.mu.Unlock()
	timer := time.AfterFunc(flushTimeout, r.cancel)
	defer timer.Stop()
	r.taskSenders.Wait()
	r.cancel()
	r.availabilitySenders.Wait()
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// available takes the availability a part computed.
func (m *member) available(a Availability, generation int64) {
	m.report(hosting.Report{
		Available: a.Available, Reason: string(a.Reason), Since: a.Since.UTC().Format(time.RFC3339),
		ObservedGeneration: generation,
	})
}

// report makes next the availability to report, and wakes its sender where it changed (REP-2).
func (m *member) report(next hosting.Report) {
	m.mu.Lock()
	changed := m.latest == nil || m.latest.Available != next.Available || m.latest.Reason != next.Reason ||
		m.latest.ObservedGeneration != next.ObservedGeneration || m.latest.Message != next.Message
	if changed {
		m.latest = &next
		// Signalled under mu, so the sender that reads latest takes this signal with it.
		signal(m.availability)
	}
	m.mu.Unlock()
}

// unassigned ends the availability reports of a bot the host no longer has.
func (m *member) unassigned() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.latest = nil
}

// TaskStarted queues the report of a task taken (TASK-2).
func (m *member) TaskStarted(summary string) {
	m.mu.Lock()
	m.task, m.summary = newTaskID(), summary
	m.tasks = append(m.tasks, taskReport{id: m.task, task: hosting.Task{Summary: summary}})
	m.mu.Unlock()
	signal(m.queued)
}

// TaskEnded queues the report of the task in hand's end (TASK-2).
func (m *member) TaskEnded(outcome TaskOutcome, from []TaskLink) {
	m.mu.Lock()
	m.tasks = append(m.tasks, taskReport{id: m.task, task: hosting.Task{
		Summary: m.summary, Outcome: string(outcome), Links: links(from),
	}})
	m.mu.Unlock()
	signal(m.queued)
}

// sendAvailability sends the bot's availability on each change and again every reportAgain while it
// is assigned (REP-2). A failed attempt is made again after a back-off.
func (r *reports) sendAvailability(m *member) {
	retry := backoff{}
	for r.ctx.Err() == nil {
		m.mu.Lock()
		var report *hosting.Report
		// A change already in latest wakes no second send.
		select {
		case <-m.availability:
		default:
		}
		if m.latest != nil {
			copied := *m.latest
			report = &copied
		}
		m.mu.Unlock()
		if report == nil {
			select {
			case <-m.availability:
			case <-r.ctx.Done():
			}
			continue
		}
		wait := reportAgain
		err := r.client.put(r.ctx, availabilityPath(m.name), report)
		switch {
		case err == nil:
			retry.reset()
		case r.ctx.Err() != nil:
			return
		default:
			r.options.Logger.Warn("availability not reported", "bot", m.name, "error", err)
			if repeatable(err) {
				wait = retry.next(err)
			}
		}
		// A change cuts the wait after a report that was taken, not a failed one's back-off.
		wake := m.availability
		if err != nil && repeatable(err) {
			wake = nil
		}
		r.sleep(wait, wake)
	}
}

// sleep waits d, or until wake is signalled or the senders end.
func (r *reports) sleep(d time.Duration, wake <-chan struct{}) {
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-wake:
			cancel()
		case <-ctx.Done():
		}
	}()
	_ = r.client.sleep(ctx, d)
	cancel()
	<-done
}

// sendTasks sends the bot's task reports one at a time, in order, each until it is answered otherwise
// than TASK-3 repeats. It returns once the host closes and none is queued.
func (r *reports) sendTasks(m *member) {
	retry := backoff{}
	for r.ctx.Err() == nil {
		m.mu.Lock()
		if len(m.tasks) == 0 {
			closing := m.closing
			m.mu.Unlock()
			if closing {
				return
			}
			select {
			case <-m.queued:
			case <-r.ctx.Done():
			}
			continue
		}
		next := m.tasks[0]
		m.mu.Unlock()
		err := r.client.put(r.ctx, taskPath(m.name, next.id), next.task)
		if r.ctx.Err() != nil {
			return
		}
		if repeatable(err) {
			r.options.Logger.Warn("task not reported; sending it again", "bot", m.name, "task", next.id, "error", err)
			r.sleep(retry.next(err), nil)
			continue
		}
		if err != nil {
			r.options.Logger.Warn("task report refused; dropped", "bot", m.name, "task", next.id, "error", err)
		}
		retry.reset()
		m.mu.Lock()
		m.tasks = m.tasks[1:]
		m.mu.Unlock()
	}
}
