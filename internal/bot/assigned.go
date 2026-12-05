package bot

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// The configurations a host of an assignment refuses at start.
var (
	errHostingSources   = errors.New("--hosting-url, --bots-dir and --bot-file are three sources of Bots; give one")
	errHostingNamespace = errors.New("--hosting-url takes its namespace from the assignment; give no --namespace")
	errNoHostingFiles   = errors.New("--hosting-url needs --hosting-trust-file and --hosting-credential-file")
	errNoHostingURL     = errors.New("--hosting-trust-file, --hosting-credential-file and --binding-credential-dir need --hosting-url")
)

// assigned runs one part per Bot the place assigns the host by interface 9, and reports each one's
// availability and tasks, until ctx ends.
func (s *service) assigned(ctx context.Context) error {
	o := s.options
	switch {
	case o.BotFile != "" || o.BotsDir != "":
		return errHostingSources
	case o.Namespace != "":
		return errHostingNamespace
	case o.MailboxURL != "" || o.MailboxOrigin != "" || o.GaramRootFile != "" || o.BotGRN != "":
		return errHostMailbox
	case o.ToolSubjectDir != "":
		return errHostToolSubject
	}
	client, err := newHostingClient(o)
	if err != nil {
		return err
	}
	reports := newReports(ctx, client, o)
	h := &host{options: o, slots: map[string]*slot{}, awaiting: true}
	var pc bool
	h.prepare = hostedPart(reports, func() bool { return pc })
	h.failed = func(name string, generation int64, reason Reason, message string) {
		reports.member(name).report(unavailable(string(reason), generation, message, o.Now()))
	}
	// Parts stop first, so the tasks they cut short are queued before the reports are flushed.
	defer reports.close()
	defer h.stopAll()
	if err := h.write(StateRunning); err != nil {
		return err
	}
	o.Logger.Info("host running", "hosting", o.HostingURL)

	assignments := make(chan hosting.Assignment)
	pollCtx, stopPoll := context.WithCancel(ctx)
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		poll(pollCtx, client, o, assignments)
	}()
	defer func() {
		stopPoll()
		<-polled
	}()

	heartbeat := time.NewTicker(o.HeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			o.Logger.Info("host stopping")
			h.stopAll()

			return h.write(StateStopped)
		case assignment := <-assignments:
			pc = assignment.PC
			h.assign(ctx, assignment, reports)
		case <-heartbeat.C:
		}
		if err := h.write(StateRunning); err != nil {
			o.Logger.Error("host status not written", "error", err)
		}
	}
}

// hostedPart gives a part what only a host of an assignment has: its name in Garam-Bot, the place's
// pc fact (PLACE-1), and the bot's reports and drain flag.
func hostedPart(reports *reports, pc func() bool) func(*service, *v1alpha1.Bot) {
	return func(part *service, bot *v1alpha1.Bot) {
		member := reports.member(bot.Name)
		part.botHeader, part.userLogin = bot.Name, pc()
		part.available = member.available
		part.options.TaskHooks = func(BotRef) (TaskReporter, *Drain) { return member, member.drain }
	}
}

// poll long-polls the assignment (ASSIGN-2), handing each answer of a new cursor to assignments.
func poll(ctx context.Context, client *hostingClient, o Options, assignments chan<- hosting.Assignment) {
	cursor := ""
	retry := backoff{}
	for ctx.Err() == nil {
		assignment, err := client.assignment(ctx, cursor)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			o.Logger.Warn("assignment not read; keeping the bots hosted", "error", err)
			if client.sleep(ctx, retry.next(err)) != nil {
				return
			}
			continue
		}
		retry.reset()
		if assignment.Cursor == cursor {
			continue
		}
		cursor = assignment.Cursor
		select {
		case assignments <- assignment:
		case <-ctx.Done():
			return
		}
	}
}

// assign starts, stops and restarts parts to match the assignment (ASSIGN-3). A part is restarted
// where its `bot` or `binding` changed, and a change of `drain` reaches it as it runs.
func (h *host) assign(ctx context.Context, a hosting.Assignment, reports *reports) {
	o := h.options
	h.mu.Lock()
	defer h.mu.Unlock()
	h.awaiting = false
	h.options.Namespace = a.Namespace

	type wanted struct {
		verdict
		name       string
		generation int64
		drain      bool
		binding    json.RawMessage
	}
	want := map[string]wanted{}
	claimed := map[string]string{}
	for i, b := range a.Bots {
		// The name and generation are read apart from the Bot, so one that is refused is still
		// reported under them.
		var head struct {
			Metadata struct {
				Name       string `json:"name"`
				Generation int64  `json:"generation"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal(b.Bot, &head)
		file := head.Metadata.Name
		if _, taken := want[file]; taken || validBotName(file) != nil {
			file = fmt.Sprintf("#%d", i)
		}
		v := h.judge(file, b.Bot, claimed)
		v.key = a.Namespace + "\n" + canonical(b.Bot) + "\n" + canonical(b.Binding)
		w := wanted{verdict: v, generation: head.Metadata.Generation, drain: b.Drain, binding: b.Binding}
		if validBotName(file) == nil {
			w.name = file
		}
		want[file] = w
	}

	for file, sl := range h.slots {
		if _, present := want[file]; !present {
			h.stopLocked(sl)
			delete(h.slots, file)
			if validBotName(file) == nil {
				reports.member(file).unassigned()
			}
		}
	}
	for file, w := range want {
		// The flag is set before a part starts, so one that starts draining takes no message
		// (DRAIN-1).
		if w.name != "" {
			reports.member(w.name).drain.Set(w.drain)
		}
		sl, present := h.slots[file]
		if present && sl.key == w.key {
			continue
		}
		if present {
			h.stopLocked(sl)
		}
		sl = &slot{key: w.key, binding: w.binding, HostedBot: HostedBot{File: file, Name: w.name, Generation: w.generation, Since: o.Now()}}
		h.slots[file] = sl
		if w.bot == nil {
			sl.State, sl.Message = string(w.reason), w.message
			o.Logger.Warn("assigned bot not hosted", "bot", file, "reason", w.reason, "error", w.message)
			if w.name != "" {
				h.failed(w.name, w.generation, w.reason, w.message)
			}
			continue
		}
		// A part about to start is Starting.
		h.failed(w.name, w.generation, Reason(AvailabilityStarting), "")
		h.startLocked(ctx, sl, w.bot)
	}
}

// canonical is raw with its members in one order, so a rewriting that changes nothing restarts nothing.
func canonical(raw json.RawMessage) string {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return string(raw)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

func unavailable(reason string, generation int64, message string, now time.Time) hosting.Report {
	for len(message) > hosting.MaxMessageBytes {
		_, size := utf8.DecodeLastRuneInString(message)
		message = message[:len(message)-size]
	}
	return hosting.Report{Reason: reason, Since: now.UTC().Format(time.RFC3339), ObservedGeneration: generation, Message: message}
}

// taskPath is the path of the bot's task.
func taskPath(bot, task string) string {
	return hosting.BotsPath + url.PathEscape(bot) + hosting.TasksSegment + url.PathEscape(task)
}

func availabilityPath(bot string) string {
	return hosting.BotsPath + url.PathEscape(bot) + hosting.AvailabilitySuffix
}

// newTaskID is a DNS label new for each task (TASK-1).
func newTaskID() string { return "t-" + strings.ToLower(rand.Text()) }

func links(from []TaskLink) []daemon.Link {
	var to []daemon.Link
	for _, link := range from {
		to = append(to, daemon.Link{URL: link.URL, Title: link.Title})
	}
	return to
}
