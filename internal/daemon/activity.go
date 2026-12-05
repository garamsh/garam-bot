package daemon

import (
	"slices"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

// activity is a Bot's tasks as its host tells them (ACT-1, TASK-4). It is held in memory alone
// (ACT-6).
type activity struct {
	// currentID is the identifier of the task in hand, empty where there is none.
	currentID string
	current   v1alpha1.CurrentTask
	// finished is newest first (ACT-2).
	finished []v1alpha1.FinishedTask
	// ended holds when each task ended, by its identifier, so its later reports change nothing.
	ended map[string]time.Time
}

// view is the activity as the local API answers it (ACT-2). A nil activity holds nothing.
func (a *activity) view(oldest time.Time) v1alpha1.Activity {
	view := v1alpha1.Activity{Finished: []v1alpha1.FinishedTask{}}
	if a == nil {
		return view
	}
	if a.currentID != "" {
		current := a.current
		view.Current = &current
	}
	// A read may come before the next tick drops what is past its time (ACT-5).
	for _, task := range a.finished {
		if !task.FinishedAt.Before(oldest) {
			view.Finished = append(view.Finished, task)
		}
	}
	return view
}

func (a *activity) busy() bool { return a != nil && a.currentID != "" }

// finish records a task as ended, keeping the newest v1alpha1.MaxFinished (ACT-5).
func (a *activity) finish(id, summary, outcome string, links []v1alpha1.Link, at time.Time) {
	a.ended[id] = at
	// Prepended, so of two tasks that finished in one second the later recorded stays first.
	a.finished = slices.Insert(a.finished, 0,
		v1alpha1.FinishedTask{Summary: summary, FinishedAt: at, Outcome: outcome, Links: links})
	// A report may name a time before one already recorded.
	slices.SortStableFunc(a.finished, func(x, y v1alpha1.FinishedTask) int { return y.FinishedAt.Compare(x.FinishedAt) })
	a.finished = a.finished[:min(len(a.finished), v1alpha1.MaxFinished)]
	if id == a.currentID {
		a.currentID, a.current = "", v1alpha1.CurrentTask{}
	}
}

// cancel records the task in hand, if there is one, as cancelled, and reports whether there was one
// (ACT-4, TASK-5).
func (a *activity) cancel(at time.Time) bool {
	if !a.busy() {
		return false
	}
	a.finish(a.currentID, a.current.Summary, v1alpha1.OutcomeCancelled, nil, at)
	return true
}

// take records one report of a task, and reports whether it changed anything (TASK-4).
func (a *activity) take(id string, t hosting.Task, at time.Time) bool {
	if _, ended := a.ended[id]; ended {
		return false
	}
	switch {
	case t.Outcome != "":
		a.finish(id, t.Summary, t.Outcome, t.Links, at)
	case a.currentID == id:
		return false
	default:
		a.cancel(at)
		a.currentID, a.current = id, v1alpha1.CurrentTask{Summary: t.Summary, StartedAt: at}
	}
	return true
}

// age drops what finished before oldest, and reports whether the answered activity changed (ACT-5).
func (a *activity) age(oldest time.Time) bool {
	for id, at := range a.ended {
		if at.Before(oldest) {
			delete(a.ended, id)
		}
	}
	held := len(a.finished)
	a.finished = slices.DeleteFunc(a.finished, func(t v1alpha1.FinishedTask) bool { return t.FinishedAt.Before(oldest) })
	return len(a.finished) != held
}
