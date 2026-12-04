package reference

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

// StartTask is a Bot's host telling the daemon that a task began (ACT-1, ACT-8).
func (s *Server) StartTask(name, summary string) error {
	if summary == "" || strings.ContainsAny(summary, "\r\n") || len([]rune(summary)) > v1alpha1.MaxSummary {
		return errors.New("a summary is one line of 1 to 200 characters")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[v1alpha1.KindBot+"/"+name]; !ok {
		return errors.New("no such Bot")
	}
	if s.stopped[name] || s.stopping[name] {
		return errors.New("a stopped or stopping Bot takes no new message")
	}
	s.endTaskLocked(name, v1alpha1.OutcomeCancelled, nil)
	activity := s.activityLocked(name)
	activity.Current = &v1alpha1.CurrentTask{Summary: summary, StartedAt: s.now()}
	s.activity[name] = &activity
	s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
	return nil
}

// EndTask is a Bot's host telling the daemon that its current task ended, ago before now: a fixture
// records an old task with it (ACT-5). It completes a pending stop (STOP-7).
func (s *Server) EndTask(name, outcome string, links []v1alpha1.Link, ago time.Duration) error {
	if len(links) > v1alpha1.MaxLinks {
		return errors.New("too many links")
	}
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || len(l.URL) > v1alpha1.MaxLinkURL {
			return errors.New("a link is an http or https URL of at most 2048 bytes")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activityLocked(name).Current == nil {
		return errors.New("no current task")
	}
	s.finishLocked(name, outcome, links, s.now().Add(-ago))
	if s.stopping[name] {
		s.completeStopLocked(name)
	}
	return nil
}

func (s *Server) now() time.Time { return s.opts.Now().UTC().Truncate(time.Second) }

// activityLocked is a copy of a Bot's activity, empty where it has none. s.mu is held.
func (s *Server) activityLocked(name string) v1alpha1.Activity {
	if a, ok := s.activity[name]; ok {
		return v1alpha1.Activity{Current: a.Current, Finished: slices.Clone(a.Finished)}
	}
	return v1alpha1.Activity{Finished: []v1alpha1.FinishedTask{}}
}

// endTaskLocked records a Bot's current task, if it has one, as ended now. s.mu is held.
func (s *Server) endTaskLocked(name, outcome string, links []v1alpha1.Link) {
	if s.activityLocked(name).Current != nil {
		s.finishLocked(name, outcome, links, s.now())
	}
}

// finishLocked moves the current task into the finished ones, newest first (ACT-2, ACT-5). s.mu is held.
func (s *Server) finishLocked(name, outcome string, links []v1alpha1.Link, at time.Time) {
	a := s.activity[name]
	// Prepended, so of two tasks that finished in one second the later recorded stays first.
	a.Finished = slices.Insert(a.Finished, 0, v1alpha1.FinishedTask{Summary: a.Current.Summary, FinishedAt: at, Outcome: outcome, Links: links})
	a.Current = nil
	slices.SortStableFunc(a.Finished, func(x, y v1alpha1.FinishedTask) int { return y.FinishedAt.Compare(x.FinishedAt) })
	a.Finished = a.Finished[:min(len(a.Finished), v1alpha1.MaxFinished)]
	s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
}

// ageActivityLocked drops the finished tasks older than the 24 hours they are kept (ACT-5). s.mu is
// held.
func (s *Server) ageActivityLocked() {
	oldest := s.now().Add(-v1alpha1.FinishedKept)
	for name, a := range s.activity {
		kept := slices.DeleteFunc(slices.Clone(a.Finished), func(t v1alpha1.FinishedTask) bool { return t.FinishedAt.Before(oldest) })
		if len(kept) != len(a.Finished) {
			a.Finished = kept
			s.changed(v1alpha1.ChangeObject, v1alpha1.KindBot+"/"+name)
		}
	}
}

func (s *Server) getActivity(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[v1alpha1.KindBot+"/"+name]; !ok {
		fail(w, http.StatusNotFound, v1alpha1.ErrNotFound, "no such Bot")
		return
	}
	s.ageActivityLocked()
	answer(w, http.StatusOK, s.activityLocked(name))
}
