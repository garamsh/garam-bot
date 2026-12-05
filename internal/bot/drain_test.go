package bot_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/agent/v1alpha1/agentfake"
	"github.com/garamsh/garam-bot/internal/bot"
)

// fakeMailbox hands out the messages posted to it, and records what the driver does with them.
type fakeMailbox struct {
	posted chan bot.Message

	mu      sync.Mutex
	waiting int
	done    []string
}

func newFakeMailbox() *fakeMailbox { return &fakeMailbox{posted: make(chan bot.Message, 8)} }

func (f *fakeMailbox) post(id, from, body string) {
	f.posted <- bot.Message{ID: id, Input: []agent.Input{{From: from, Text: body}}}
}

func (f *fakeMailbox) Next(ctx context.Context) (bot.Message, error) {
	f.count(1)
	defer f.count(-1)
	if err := ctx.Err(); err != nil {
		return bot.Message{}, err
	}
	select {
	case m := <-f.posted:
		return m, nil
	case <-ctx.Done():
		return bot.Message{}, ctx.Err()
	}
}

func (f *fakeMailbox) count(by int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waiting += by
}

func (f *fakeMailbox) Done(_ context.Context, m bot.Message, _ agent.Outcome) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, m.ID)
	return nil
}

// polled is whether a Next is under way.
func (f *fakeMailbox) polled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waiting > 0
}

// taskReports records what a TaskReporter is told.
type taskReports struct {
	mu   sync.Mutex
	told []string
}

func (r *taskReports) TaskStarted(summary string) { r.add("started " + summary) }

func (r *taskReports) TaskEnded(outcome bot.TaskOutcome, _ []bot.TaskLink) {
	r.add("ended " + string(outcome))
}

func (r *taskReports) add(told string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.told = append(r.told, told)
}

func (r *taskReports) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.told)
}

// startReporting runs a driver at p on source until the returned stop is called, or the test ends.
func startReporting(t *testing.T, p *adapterPlace, source bot.MessageSource, tasks bot.TaskReporter, drain *bot.Drain) (stop func()) {
	t.Helper()
	driver, err := bot.NewDriver(bot.DriverConfig{
		Bot: driverBot(agentfake.Harness), Place: p, Messages: source, Tasks: tasks, Drain: drain, Sleep: (&sleeps{}).sleep,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		driver.Run(ctx)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func stopTask(t *testing.T, p *adapterPlace, id string) {
	t.Helper()
	status, data := p.call(http.MethodPost, "sessions/bot/tasks/"+id+"/stop", nil)
	require.Equal(t, http.StatusAccepted, status, string(data))
}

func taskRunning(p *adapterPlace, id string) func() bool {
	return func() bool { s, ok := p.session(); return ok && s.Task == id }
}

func TestDriver_ReportsEachMessageAsATaskSummarisedBySenderAndNeverByBody(t *testing.T) {
	p := startAdapter(t)
	mailbox, told := newFakeMailbox(), &taskReports{}
	startReporting(t, p, mailbox, told, nil)
	mailbox.post("1", "Ada\nLovelace", "the secret body")
	mailbox.post("2", strings.Repeat("é", 300), "another body")
	mailbox.post("3", "", "a third body")
	mailbox.posted <- bot.Message{ID: "4"}

	require.Eventually(t, func() bool { return len(told.all()) == 8 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, []string{
		"started Message from Ada Lovelace", "ended done",
		"started Message from " + strings.Repeat("é", 187), "ended done",
		"started Message", "ended done",
		"started Message", "ended failed",
	}, told.all())
}

func TestDriver_ReportsATaskStoppedOrCutShortByTheProcessEndingAsCancelled(t *testing.T) {
	p := startAdapter(t)
	mailbox, told := newFakeMailbox(), &taskReports{}
	stop := startReporting(t, p, mailbox, told, nil)
	mailbox.post("1", "Ada", agentfake.HoldText)
	require.Eventually(t, taskRunning(p, "1"), 5*time.Second, time.Millisecond)
	stopTask(t, p, "1")
	require.Eventually(t, func() bool { return len(told.all()) == 2 }, 5*time.Second, time.Millisecond)
	mailbox.post("2", "Ada", agentfake.HoldText)
	require.Eventually(t, taskRunning(p, "2"), 5*time.Second, time.Millisecond)
	stop()

	assert.Equal(t, []string{
		"started Message from Ada", "ended cancelled",
		"started Message from Ada", "ended cancelled",
	}, told.all())
}

func TestDriver_FinishesTheTaskInHandWhileDrainedTakesNoOtherAndResumes(t *testing.T) {
	p := startAdapter(t)
	mailbox, told, drain := newFakeMailbox(), &taskReports{}, &bot.Drain{}
	startReporting(t, p, mailbox, told, drain)
	mailbox.post("1", "Ada", agentfake.HoldText)
	require.Eventually(t, taskRunning(p, "1"), 5*time.Second, time.Millisecond)

	drain.Set(true)
	mailbox.post("2", "Grace", "waits")
	assert.Equal(t, []string{"started Message from Ada"}, told.all(), "the task in hand is not ended by the drain")
	stopTask(t, p, "1")
	require.Eventually(t, func() bool { return len(told.all()) == 2 }, 5*time.Second, time.Millisecond)
	assert.Never(t, func() bool { return mailbox.polled() || len(told.all()) > 2 }, 200*time.Millisecond, time.Millisecond,
		"a message is asked for while drained")

	drain.Set(false)
	require.Eventually(t, func() bool { return len(told.all()) == 4 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, []string{"started Message from Grace", "ended done"}, told.all()[2:])
}

func TestDriver_EndsAWaitForAMessageWhenDrainedAndAsksAgainOnceResumed(t *testing.T) {
	p := startAdapter(t)
	mailbox, told, drain := newFakeMailbox(), &taskReports{}, &bot.Drain{}
	startReporting(t, p, mailbox, told, drain)
	require.Eventually(t, mailbox.polled, 5*time.Second, time.Millisecond)

	drain.Set(true)
	require.Eventually(t, func() bool { return !mailbox.polled() }, 5*time.Second, time.Millisecond)
	mailbox.post("1", "Ada", "waits")
	assert.Never(t, func() bool { return len(told.all()) > 0 }, 200*time.Millisecond, time.Millisecond)

	drain.Set(false)
	require.Eventually(t, func() bool { return len(told.all()) == 2 }, 5*time.Second, time.Millisecond)
}

// The inbox alone: a Mailbox cannot acknowledge without taking a message (see bot.Drain).
func TestDriver_RemovesAnInboxMessageBeforeReportingItsEndSoAStopWhileDrainedRedeliversNothing(t *testing.T) {
	p := startAdapter(t)
	dir, drain := t.TempDir(), &bot.Drain{}
	writeFile(t, filepath.Join(dir, "1"), agentfake.HoldText)
	told := &endedWith{file: filepath.Join(dir, "1")}
	stop := startReporting(t, p, bot.NewInbox(dir, time.Millisecond, nil, nil), told, drain)
	require.Eventually(t, taskRunning(p, "1"), 5*time.Second, time.Millisecond)
	drain.Set(true)
	stopTask(t, p, "1")
	require.Eventually(t, func() bool { return len(told.all()) == 2 }, 5*time.Second, time.Millisecond)
	stop()

	assert.False(t, told.heldAtEnd.Load(), "the end was reported before the message was removed")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	m, err := bot.NewInbox(dir, time.Millisecond, nil, nil).Next(ctx)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "the next process is handed %q again", m.ID)
}

// endedWith records whether file was still there as a task's end was reported.
type endedWith struct {
	taskReports
	file      string
	heldAtEnd atomic.Bool
}

func (e *endedWith) TaskEnded(outcome bot.TaskOutcome, links []bot.TaskLink) {
	_, err := os.Stat(e.file)
	e.heldAtEnd.Store(err == nil)
	e.taskReports.TaskEnded(outcome, links)
}
