package bot

import (
	"strings"
	"unicode"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
)

// TaskReporter is told of a Bot's tasks, a task being one message handled: one TaskStarted as the
// message is taken, and one TaskEnded when it is done with. The driver calls it between its own steps,
// one call at a time, so neither may block.
type TaskReporter interface {
	// TaskStarted is told the task's summary: one line of at most maxSummary characters, holding no
	// part of the message's body (interface 12's ACT-3).
	TaskStarted(summary string)
	// TaskEnded is told how the task in hand ended, and the links the Bot's adapter reported for it,
	// which interface 2 has no event for yet.
	TaskEnded(outcome TaskOutcome, links []TaskLink)
}

// TaskOutcome is how a task ended, as interface 12's ACT-4 names it.
type TaskOutcome string

const (
	// TaskDone is a task the harness completed.
	TaskDone TaskOutcome = "done"
	// TaskFailed is a task the harness failed, or a message no task could be made of.
	TaskFailed TaskOutcome = "failed"
	// TaskCancelled is a task a stop, or the end of the bot's process, cut short.
	TaskCancelled TaskOutcome = "cancelled"
)

// TaskLink is one link a task's adapter reported.
type TaskLink struct {
	URL   string
	Title string
}

// noReports is the reporter of a bot given none.
type noReports struct{}

func (noReports) TaskStarted(string)                {}
func (noReports) TaskEnded(TaskOutcome, []TaskLink) {}

func taskOutcome(outcome agent.Outcome) TaskOutcome {
	switch outcome {
	case agent.OutcomeCompleted:
		return TaskDone
	case agent.OutcomeStopped:
		return TaskCancelled
	default:
		return TaskFailed
	}
}

// maxSummary is the most characters a task's summary holds.
const maxSummary = 200

// summaryOf names m's task by who sent it, never by what it says. A source that names no sender, as
// the inbox does not, gives a bare "Message".
func summaryOf(m Message) string {
	summary := "Message"
	if len(m.Input) > 0 {
		sender := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
				return ' '
			}
			return r
		}, m.Input[0].From))
		if sender != "" {
			summary += " from " + sender
		}
	}
	if runes := []rune(summary); len(runes) > maxSummary {
		summary = string(runes[:maxSummary])
	}
	return summary
}
