package conformance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/garamsh/garam-bot/api/agent/v1alpha1"
	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
)

// Cases returns every case of the suite.
func Cases() []Case {
	return []Case{
		{Requirement: "AUTH-1", Name: "a request without the workspace's token is refused", run: unauthorized},
		{Requirement: "INFO-1", Name: "info names the harness and the release", run: info},
		{Requirement: "WIRE-1", Name: "a body member the adapter does not know is refused", run: unknownMember},
		{Requirement: "SES-1", Name: "a session is idempotent by identifier and one lives at a time", run: sessionIdempotent},
		{Requirement: "SES-1", Name: "a spec that breaks a rule is refused", run: sessionInvalid},
		{Requirement: "SES-2", Name: "a session answers its spec and state", run: sessionRead},
		{Requirement: "SES-3", Name: "delete is idempotent and frees the adapter", run: sessionDelete},
		{Requirement: "TASK-1", Name: "a task is idempotent by identifier and one runs at a time", run: taskIdempotent},
		{Requirement: "TASK-2", Name: "a stopped task ends stopped", run: taskStop},
		{Requirement: "EVT-1", Name: "events are numbered from 1 and read after a sequence number", run: eventsNumbered},
		{Requirement: "EVT-1", Name: "an events read holds until an event is added", run: eventsHold},
		{Requirement: "EVT-2", Name: "a task's last event is its one taskDone", run: taskDoneLast},
		{Requirement: "MEM-1", Name: "the harness's answer is a message event", run: answered},
		{Requirement: "MODEL-1", Name: "model requests go to the gateway with the token file's token", run: modelCalls},
		{
			Requirement: "MODEL-2", Name: "model requests verify the gateway against the trust file's roots alone, read again when it changes",
			run: modelTrust,
		},
		{
			Requirement: "TOOL-1", Name: "the harness reaches only the session's MCP servers, with their token files' tokens",
			run: toolCalls,
		},
		{
			Requirement: "TOOL-2", Name: "tool requests verify each server against its trust file's roots alone, read again when it changes",
			run: toolTrust,
		},
		{Requirement: "SVC-2", Name: "a session names only services info presents", run: servicesPresented},
	}
}

func servicesPresented(t *testing.T, s *Subject) {
	t.Cleanup(func() { _, _ = s.send(context.Background(), s.Token, http.MethodDelete, "sessions/services", nil) })
	var i v1alpha1.Info
	r := s.call(t, http.MethodGet, "info", nil)
	r.want(t, "GET info", http.StatusOK, "")
	r.decode(t, "GET info", &i)
	spec := s.spec("services")
	spec.Services = []v1alpha1.Service{{
		Name: v1alpha1.ServiceCodehub, URL: "https://codehub.conformance.invalid",
		TokenFile: v1alpha1.ServiceTokenDir + v1alpha1.ServiceCodehub + "/token",
	}}
	if slices.Contains(i.Services, v1alpha1.ServiceCodehub) {
		s.call(t, http.MethodPut, "sessions/services", spec).want(t, "PUT codehub, which info presents", http.StatusCreated, "")
		return
	}
	s.call(t, http.MethodPut, "sessions/services", spec).want(t, "PUT codehub, which info does not present", http.StatusBadRequest, v1alpha1.CodeInvalid)
	s.call(t, http.MethodPut, "sessions/services", s.spec("services")).want(t, "PUT no service", http.StatusCreated, "") // control
}

// modelCalls runs two tasks, the token file rewritten between them with a token for another bot, so
// a harness that read the file once and kept its token is told apart from one that reads it for each
// request.
func modelCalls(t *testing.T, s *Subject) {
	if s.Gateway == nil || s.WriteModelToken == nil {
		t.Skip("the subject gives no recording model gateway, or no way to write the model token file")
	}
	rewritten := s.ModelBot
	rewritten.Name, rewritten.UID = rewritten.Name+"-rewritten", rewritten.UID+"-rewritten"
	refused := s.Gateway.Refused()
	s.session(t, "model")
	for i, bot := range []gateway.TokenRequest{s.ModelBot, rewritten} {
		issued, err := s.Gateway.Issue(bot)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteModelToken(issued.Token); err != nil {
			t.Fatal(err)
		}
		before := len(s.Gateway.Requests())
		task := fmt.Sprintf("model-%d", i)
		s.task(t, "model", task, "Reply with the word ready.")
		s.until(t, "model", 0, doneOf(task))
		calls := s.Gateway.Requests()[before:]
		if len(calls) == 0 {
			t.Fatalf("task %s made no model request to the gateway", task)
		}
		for _, c := range calls {
			if c.Bot != bot {
				t.Fatalf("a model request of task %s carried the token of %+v, want the token file's, of %+v", task, c.Bot, bot)
			}
		}
	}
	if n := s.Gateway.Refused() - refused; n > 0 {
		t.Fatalf("the gateway refused %d model requests: the harness sent another credential", n)
	}
}

// modelTrust runs two tasks: the first with the trust file holding a root the gateway's certificate
// does not chain to, so no request of it may reach the gateway, and the second with the file
// rewritten to the gateway's root, so a harness that read the file once, or trusts the system's roots
// as well, is told apart from one that trusts the file alone and reads it again.
func modelTrust(t *testing.T, s *Subject) {
	if s.Gateway == nil || s.WriteModelToken == nil || s.WriteModelTrust == nil || len(s.GatewayTrust) == 0 ||
		s.Session.Model.TrustFile == "" {
		t.Skip("the subject gives no gateway over TLS with its root, no way to write the trust file, or no trust file")
	}
	t.Cleanup(func() { _ = s.WriteModelTrust(s.GatewayTrust) })
	issued, err := s.Gateway.Issue(s.ModelBot)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteModelToken(issued.Token); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteModelTrust(otherRoot(t)); err != nil {
		t.Fatal(err)
	}
	s.session(t, "trust")
	before := len(s.Gateway.Requests())
	s.task(t, "trust", "untrusted", "Reply with the word ready.")
	s.until(t, "trust", 0, doneOf("untrusted"))
	if n := len(s.Gateway.Requests()) - before; n > 0 {
		t.Fatalf("%d model requests reached a gateway whose root the trust file does not hold", n)
	}
	if err := s.WriteModelTrust(s.GatewayTrust); err != nil {
		t.Fatal(err)
	}
	s.task(t, "trust", "trusted", "Reply with the word ready.")
	s.until(t, "trust", 0, doneOf("trusted"))
	if len(s.Gateway.Requests()) == before {
		t.Fatal("no model request reached the gateway once the trust file held its root: the file was not read again")
	}
}

// toolCalls runs two tasks, every tool's token file rewritten between them, and checks each request
// the stub took: it reached one of the session's servers, with that server's token as its file held it.
func toolCalls(t *testing.T, s *Subject) {
	if s.Tools == nil || s.WriteToolToken == nil || len(s.Session.Tools) == 0 {
		t.Skip("the subject gives no MCP server stub, no way to write a tool's token file, or no tool")
	}
	paths := map[string]string{}
	for _, tool := range s.Session.Tools {
		u, err := url.Parse(tool.URL)
		if err != nil {
			t.Fatal(err)
		}
		paths[u.Path] = tool.Name
	}
	s.session(t, "tools")
	for round := range 2 {
		tokens := map[string]string{}
		for _, tool := range s.Session.Tools {
			tokens[tool.Name] = fmt.Sprintf("conformance-%s-%d-%s", tool.Name, round, rand.Text())
			if err := s.WriteToolToken(tool.Name, tokens[tool.Name]); err != nil {
				t.Fatal(err)
			}
		}
		before := len(s.Tools.Requests())
		task := fmt.Sprintf("tools-%d", round)
		s.task(t, "tools", task, "Call the echo tool of each MCP server you have, with the text ready.")
		s.until(t, "tools", 0, doneOf(task))
		reached := map[string]bool{}
		for _, c := range s.Tools.Requests()[before:] {
			name, ok := paths[c.Path]
			if !ok {
				t.Fatalf("task %s reached %s, which is no server of the session", task, c.Path)
			}
			if c.Token != tokens[name] {
				t.Fatalf("a request of task %s to %s carried another token than its token file held", task, name)
			}
			reached[name] = true
		}
		for _, tool := range s.Session.Tools {
			if !reached[tool.Name] {
				t.Fatalf("task %s made no request to %s", task, tool.Name)
			}
		}
	}
}

// toolTrust runs two tasks: the first with every tool's trust file holding a root the stub's
// certificate does not chain to, so no request of it may reach the stub, and the second with the
// files rewritten to the stub's root, so a harness that read a file once, or trusts the system's roots
// as well, is told apart from one that trusts the file alone and reads it again.
func toolTrust(t *testing.T, s *Subject) {
	if s.Tools == nil || s.WriteToolToken == nil || s.WriteToolTrust == nil || len(s.ToolTrust) == 0 ||
		len(s.Session.Tools) == 0 || slices.ContainsFunc(s.Session.Tools, func(tool v1alpha1.Tool) bool { return tool.TrustFile == "" }) {
		t.Skip("the subject gives no MCP server stub over TLS with its root, no way to write a trust file, or a tool with none")
	}
	write := func(roots []byte) {
		for _, tool := range s.Session.Tools {
			if err := s.WriteToolTrust(tool.Name, roots); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		for _, tool := range s.Session.Tools {
			_ = s.WriteToolTrust(tool.Name, s.ToolTrust)
		}
	})
	for _, tool := range s.Session.Tools {
		if err := s.WriteToolToken(tool.Name, "conformance-"+tool.Name+"-"+rand.Text()); err != nil {
			t.Fatal(err)
		}
	}
	write(otherRoot(t))
	s.session(t, "tooltrust")
	before := len(s.Tools.Requests())
	s.task(t, "tooltrust", "untrusted", "Call the echo tool of each MCP server you have, with the text ready.")
	s.until(t, "tooltrust", 0, doneOf("untrusted"))
	if n := len(s.Tools.Requests()) - before; n > 0 {
		t.Fatalf("%d tool requests reached a server whose root its trust file does not hold", n)
	}
	write(s.ToolTrust)
	s.task(t, "tooltrust", "trusted", "Call the echo tool of each MCP server you have, with the text ready.")
	s.until(t, "tooltrust", 0, doneOf("trusted"))
	if len(s.Tools.Requests()) == before {
		t.Fatal("no tool request reached a server once its trust file held its root: the file was not read again")
	}
}

// otherRoot is a self-signed root no gateway's certificate chains to.
func otherRoot(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "conformance: a root of no gateway"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func unauthorized(t *testing.T, s *Subject) {
	s.callAs(t, "", http.MethodGet, "info", nil).want(t, "GET info without a token", http.StatusUnauthorized, v1alpha1.CodeUnauthorized)
	s.callAs(t, s.Token+"x", http.MethodGet, "info", nil).want(t, "GET info with another token", http.StatusUnauthorized, v1alpha1.CodeUnauthorized)
	s.call(t, http.MethodGet, "info", nil).want(t, "GET info with the token", http.StatusOK, "") // control
}

func info(t *testing.T, s *Subject) {
	var i v1alpha1.Info
	r := s.call(t, http.MethodGet, "info", nil)
	r.want(t, "GET info", http.StatusOK, "")
	r.decode(t, "GET info", &i)
	if i.Harness == "" || i.SpecRelease == "" {
		t.Fatalf("info %+v names no harness or no release", i)
	}
}

func unknownMember(t *testing.T, s *Subject) {
	t.Cleanup(func() { _, _ = s.send(context.Background(), s.Token, http.MethodDelete, "sessions/wire", nil) })
	raw, err := json.Marshal(s.spec("wire"))
	if err != nil {
		t.Fatalf("marshal the spec: %v", err)
	}
	extra := json.RawMessage(strings.Replace(string(raw), "{", `{"conformanceUnknown":true,`, 1))
	s.call(t, http.MethodPut, "sessions/wire", extra).want(t, "PUT with an unknown member", http.StatusBadRequest, v1alpha1.CodeInvalid)
	s.call(t, http.MethodPut, "sessions/wire", json.RawMessage(raw)).want(t, "PUT without it", http.StatusCreated, "") // control
}

func sessionIdempotent(t *testing.T, s *Subject) {
	s.session(t, "ses")
	s.call(t, http.MethodPut, "sessions/ses", s.spec("ses")).want(t, "PUT again", http.StatusOK, "")
	other := s.spec("ses")
	other.Instructions += " Another instruction."
	s.call(t, http.MethodPut, "sessions/ses", other).want(t, "PUT another spec", http.StatusConflict, v1alpha1.CodeConflict)
	s.call(t, http.MethodPut, "sessions/second", s.spec("second")).want(t, "PUT a second session", http.StatusConflict, v1alpha1.CodeBusy)
}

func sessionInvalid(t *testing.T, s *Subject) {
	t.Cleanup(func() { _, _ = s.send(context.Background(), s.Token, http.MethodDelete, "sessions/invalid", nil) })
	spec := s.spec("invalid")
	spec.Model.TokenFile = "relative/token"
	s.call(t, http.MethodPut, "sessions/invalid", spec).want(t, "PUT a relative token file", http.StatusBadRequest, v1alpha1.CodeInvalid)
	both := s.spec("invalid")
	both.Model.UserLogin = true
	s.call(t, http.MethodPut, "sessions/invalid", both).want(t, "PUT the user's login with the gateway", http.StatusBadRequest, v1alpha1.CodeInvalid)
	s.call(t, http.MethodPut, "sessions/invalid", s.spec("invalid")).want(t, "PUT the spec as given", http.StatusCreated, "") // control
}

func sessionRead(t *testing.T, s *Subject) {
	s.call(t, http.MethodGet, "sessions/read", nil).want(t, "GET before PUT", http.StatusNotFound, v1alpha1.CodeNotFound)
	s.session(t, "read")
	var got v1alpha1.Session
	r := s.call(t, http.MethodGet, "sessions/read", nil)
	r.want(t, "GET", http.StatusOK, "")
	r.decode(t, "GET", &got)
	if got.ID != "read" || got.Spec.Bot.Name != s.spec("read").Bot.Name || got.State != v1alpha1.SessionIdle {
		t.Fatalf("session %+v, want read, its spec and idle", got)
	}
}

func sessionDelete(t *testing.T, s *Subject) {
	s.session(t, "gone")
	s.call(t, http.MethodDelete, "sessions/gone", nil).want(t, "DELETE", http.StatusNoContent, "")
	s.call(t, http.MethodDelete, "sessions/gone", nil).want(t, "DELETE again", http.StatusNoContent, "")
	s.call(t, http.MethodGet, "sessions/gone", nil).want(t, "GET after DELETE", http.StatusNotFound, v1alpha1.CodeNotFound)
	s.session(t, "after")
}

func taskIdempotent(t *testing.T, s *Subject) {
	s.session(t, "tasks")
	s.task(t, "tasks", "one", "Reply with the word ready.")
	s.task(t, "tasks", "one", "Reply with the word ready.")
	s.call(t, http.MethodPost, "sessions/tasks/tasks", task("one", "Another input.")).
		want(t, "POST task one with another body", http.StatusConflict, v1alpha1.CodeConflict)
	read := s.until(t, "tasks", 0, doneOf("one"))
	s.task(t, "tasks", "hold", HoldInput)
	s.call(t, http.MethodPost, "sessions/tasks/tasks", task("two", "Reply with the word ready.")).
		want(t, "POST task two while hold runs", http.StatusConflict, v1alpha1.CodeBusy)
	s.call(t, http.MethodPost, "sessions/tasks/tasks/hold/stop", nil).want(t, "stop hold", http.StatusAccepted, "")
	read = append(read, s.until(t, "tasks", read[len(read)-1].Seq, doneOf("hold"))...)
	if n := count(read, doneOf("one")); n != 1 {
		t.Fatalf("task one, posted twice, ended %d times, want once", n)
	}
}

func taskStop(t *testing.T, s *Subject) {
	s.session(t, "stop")
	s.call(t, http.MethodPost, "sessions/stop/tasks/absent/stop", nil).want(t, "stop an unknown task", http.StatusNotFound, v1alpha1.CodeNotFound)
	s.task(t, "stop", "hold", HoldInput)
	s.call(t, http.MethodPost, "sessions/stop/tasks/hold/stop", nil).want(t, "stop hold", http.StatusAccepted, "")
	read := s.until(t, "stop", 0, doneOf("hold"))
	if last := read[len(read)-1]; last.Outcome != v1alpha1.OutcomeStopped {
		t.Fatalf("hold ended %q, want %q", last.Outcome, v1alpha1.OutcomeStopped)
	}
	var got v1alpha1.Session
	s.call(t, http.MethodGet, "sessions/stop", nil).decode(t, "GET", &got)
	if got.State != v1alpha1.SessionIdle {
		t.Fatalf("the session after a stopped task is %q, want idle", got.State)
	}
}

func eventsNumbered(t *testing.T, s *Subject) {
	s.session(t, "seq")
	s.task(t, "seq", "one", "Reply with the word ready.")
	read := s.until(t, "seq", 0, doneOf("one"))
	for i, e := range read {
		if e.Seq != uint64(i)+1 {
			t.Fatalf("event %d has seq %d, want %d", i, e.Seq, i+1)
		}
	}
	var page v1alpha1.EventPage
	s.call(t, http.MethodGet, "sessions/seq/events?after=1&wait=0", nil).decode(t, "GET events after 1", &page)
	if len(page.Events) != len(read)-1 || (len(page.Events) > 0 && page.Events[0].Seq != 2) {
		t.Fatalf("events after 1: %+v, want the %d events from seq 2", page.Events, len(read)-1)
	}
	s.call(t, http.MethodGet, "sessions/seq/events?wait=51", nil).want(t, "GET events waiting 51", http.StatusBadRequest, v1alpha1.CodeInvalid)
}

func eventsHold(t *testing.T, s *Subject) {
	s.session(t, "hold")
	var page v1alpha1.EventPage
	s.call(t, http.MethodGet, "sessions/hold/events?wait=0", nil).decode(t, "GET events at once", &page)
	if len(page.Events) != 0 || page.Next != 0 {
		t.Fatalf("a new session's events: %+v, want none and next 0", page)
	}
	type result struct {
		page v1alpha1.EventPage
		at   time.Time
	}
	got := make(chan result, 1)
	go func() {
		var p v1alpha1.EventPage
		r, err := s.send(t.Context(), s.Token, http.MethodGet, "sessions/hold/events?after=0&wait=30", nil)
		if err == nil {
			err = json.Unmarshal(r.body, &p)
		}
		if err != nil {
			t.Errorf("GET events waiting: %v", err)
		}
		got <- result{p, time.Now()}
	}()
	time.Sleep(500 * time.Millisecond)
	posted := time.Now()
	s.task(t, "hold", "one", "Reply with the word ready.")
	r := <-got
	if len(r.page.Events) == 0 {
		t.Fatalf("the held read answered no event")
	}
	if r.at.Before(posted) {
		t.Fatalf("the held read answered before the task was posted")
	}
	if r.at.Sub(posted) > 25*time.Second {
		t.Fatalf("the held read answered %s after the task, not when its event was added", r.at.Sub(posted))
	}
}

func taskDoneLast(t *testing.T, s *Subject) {
	s.session(t, "done")
	s.task(t, "done", "one", "Reply with the word ready.")
	read := s.until(t, "done", 0, doneOf("one"))
	s.task(t, "done", "two", "Reply with the word ready.")
	read = append(read, s.until(t, "done", read[len(read)-1].Seq, doneOf("two"))...)
	for _, id := range []string{"one", "two"} {
		ended := false
		for _, e := range read {
			if e.Task != id {
				continue
			}
			if ended {
				t.Fatalf("task %s has event %+v after its taskDone", id, e)
			}
			ended = e.Type == v1alpha1.EventTaskDone
		}
		if n := count(read, doneOf(id)); n != 1 {
			t.Fatalf("task %s ended %d times, want once", id, n)
		}
	}
}

func answered(t *testing.T, s *Subject) {
	s.session(t, "answer")
	s.task(t, "answer", "one", "Reply with the word ready.")
	read := s.until(t, "answer", 0, doneOf("one"))
	if count(read, func(e v1alpha1.Event) bool { return e.Task == "one" && e.Type == v1alpha1.EventMessage && e.Text != "" }) == 0 {
		t.Fatalf("task one's events %+v carry no message", read)
	}
}

func count(events []v1alpha1.Event, match func(v1alpha1.Event) bool) int {
	n := 0
	for _, e := range events {
		if match(e) {
			n++
		}
	}

	return n
}
