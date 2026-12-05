package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// dialed is one open dial, or one reserved while its connections are made (DIAL-3). Its first fields
// are the authority it was opened under (DIAL-4).
type dialed struct {
	subject, pin, bot, uid string
	workspace              workspace.Name

	// The fields below are held under dials.mu.
	// conns are the process's and the workspace's ends, nil while the dial is reserved.
	conns []net.Conn
	// last is when the dial last passed a byte.
	last   time.Time
	closed bool
}

// dials holds the open dials and bounds them (DIAL-3).
type dials struct {
	max func() int
	now func() time.Time

	mu   sync.Mutex
	open map[*dialed]bool
}

func newDials(max func() int, now func() time.Time) *dials {
	return &dials{max: max, now: now, open: map[*dialed]bool{}}
}

// reserve holds a slot for d under the bounds of its Bot of the instance and of the server.
func (ds *dials) reserve(d *dialed) error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	held := 0
	for other := range ds.open {
		if other.pin == d.pin && other.bot == d.bot {
			held++
		}
	}
	switch {
	case held >= access.MaxDialsPerInstance:
		return limited("the instance's dials", time.Second)
	case len(ds.open) >= ds.max():
		r := refuse(http.StatusServiceUnavailable, access.CodeTemporarilyUnavailable, "the server's dials")
		r.retry = time.Second
		return r
	}
	d.last = ds.now()
	ds.open[d] = true
	return nil
}

// attach gives a reserved dial its connections, and answers false where it was closed meanwhile, when
// it closes them.
func (ds *dials) attach(d *dialed, conns ...net.Conn) bool {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if d.closed {
		closeAll(conns)
		return false
	}
	d.conns, d.last = conns, ds.now()
	return true
}

func (ds *dials) passed(d *dialed) {
	ds.mu.Lock()
	d.last = ds.now()
	ds.mu.Unlock()
}

// release closes d and frees its slot.
func (ds *dials) release(d *dialed) {
	ds.closeWhere(func(other *dialed) bool { return other == d })
}

// closeWhere closes and frees every dial match takes.
func (ds *dials) closeWhere(match func(*dialed) bool) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for d := range ds.open {
		if match(d) {
			d.closed = true
			closeAll(d.conns)
			delete(ds.open, d)
		}
	}
}

func (ds *dials) snapshot() []*dialed {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	out := make([]*dialed, 0, len(ds.open))
	for d := range ds.open {
		out = append(out, d)
	}
	return out
}

func closeAll(conns []net.Conn) {
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// dial opens one connection to interface 2's port in the workspace and splices it to the request's
// connection (DIAL-1).
func (s *accessServer) dial(w http.ResponseWriter, r *http.Request, c caller) error {
	if r.ProtoMajor != 1 || !strings.EqualFold(r.Header.Get("Upgrade"), access.DialProtocol) ||
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return refuse(http.StatusBadRequest, access.CodeInvalid, "a dial is an HTTP/1.1 upgrade to "+access.DialProtocol)
	}
	if err := takesNoBody(r); err != nil {
		return err
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return fmt.Errorf("the connection cannot be taken over")
	}
	t, err := s.targetOf(c)
	if err != nil {
		return err
	}
	d := &dialed{subject: c.subject, pin: c.pin, bot: c.name, uid: c.bot.UID, workspace: t.name}
	if err := s.dials.reserve(d); err != nil {
		return err
	}
	upstream, err := s.connect(r.Context(), c, t)
	if err != nil {
		s.dials.release(d)
		return err
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		s.dials.release(d)
		return fmt.Errorf("take the connection over: %w", err)
	}
	if !s.dials.attach(d, conn, upstream) {
		return nil
	}
	_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " +
		access.DialProtocol + "\r\n\r\n")
	if err := buffered.Flush(); err != nil {
		s.dials.release(d)
		return nil
	}
	go s.splice(d, buffered.Reader, conn, upstream)
	return nil
}

// connect dials the running workspace's adapter port. The connection outlives the request, so only
// the connect is bounded: one that comes after dialTimeout is closed.
func (s *accessServer) connect(ctx context.Context, c caller, t target) (net.Conn, error) {
	// The Bot's limit is taken before the first call that reaches the provider (LIMIT-1).
	if err := s.takeBot(c); err != nil {
		return nil, err
	}
	if err := s.running(ctx, t); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dialTimeout)
	defer cancel()
	type result struct {
		conn net.Conn
		err  error
	}
	done := make(chan result, 1)
	go func() {
		conn, err := s.workspace.Provider.Dial(ctx, t.name, agent.Port)
		done <- result{conn, err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			return nil, providerError(a.err)
		}
		return a.conn, nil
	case <-ctx.Done():
		go func() {
			if a := <-done; a.conn != nil {
				_ = a.conn.Close()
			}
		}()
		return nil, fmt.Errorf("the provider did not connect within %s", dialTimeout)
	}
}

// splice passes bytes both ways unchanged, reading and logging none, until either side closes
// (DIAL-1, SEC-1).
func (s *accessServer) splice(d *dialed, in *bufio.Reader, conn, upstream net.Conn) {
	defer s.dials.release(d)
	done := make(chan struct{}, 2)
	pass := func(to io.Writer, from io.Reader) {
		_, _ = io.Copy(&passing{to: to, mark: func() { s.dials.passed(d) }}, from)
		done <- struct{}{}
	}
	go pass(upstream, in)
	go pass(conn, upstream)
	<-done
}

// passing marks the dial each time bytes pass through it, for its idle time.
type passing struct {
	to   io.Writer
	mark func()
}

func (p *passing) Write(b []byte) (int, error) {
	p.mark()
	return p.to.Write(b)
}

func (s *accessServer) Run(ctx context.Context) {
	defer s.dials.closeWhere(func(*dialed) bool { return true })
	// The provider is asked apart from the checks that need none, so one that stalls delays no close
	// those checks make (DIAL-3, DIAL-4).
	var asking sync.WaitGroup
	asking.Add(1)
	go func() {
		defer asking.Done()
		s.watchProvider(ctx)
	}()
	defer asking.Wait()
	check := time.NewTicker(dialCheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			s.closeEnded()
			s.forgetEnded()
		}
	}
}

// watchProvider reports the provider and closes the dials of workspaces that stopped, until ctx ends.
func (s *accessServer) watchProvider(ctx context.Context) {
	check := time.NewTicker(dialCheck)
	defer check.Stop()
	var asked time.Time
	for {
		if s.place != nil && s.now().Sub(asked) >= providerCheck {
			asked = s.now()
			s.report(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			s.closeStopped(ctx)
		}
	}
}

// report tells the place whether the provider answers (PLACE-1).
func (s *accessServer) report(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, s.providerTimeout)
	defer cancel()
	provider := v1alpha1.Provider{Name: s.workspace.Name, Ready: true}
	if _, err := s.workspace.Provider.List(ctx); err != nil {
		s.log.Warn("the workspace provider does not answer", "provider", s.workspace.Name, "error", err)
		provider.Ready, provider.Message = false, "the provider does not answer"
	}
	s.place(provider)
}

// closeEnded closes each dial that passed no byte for DialIdle (DIAL-3), and each whose instance
// ended or whose Bot it no longer runs (DIAL-4). It asks the provider nothing.
func (s *accessServer) closeEnded() {
	for _, d := range s.dials.snapshot() {
		session, stands := s.stands(d.subject, d.pin, d.bot, d.uid)
		ended := !stands
		if !ended {
			bot, ok, err := session.Place.AccessBot(d.bot)
			ended = err != nil || !ok || bot.UID != d.uid
		}
		s.dials.mu.Lock()
		idle := d.conns != nil && s.now().Sub(d.last) > access.DialIdle
		s.dials.mu.Unlock()
		if ended || idle {
			s.dials.release(d)
		}
	}
}

// closeStopped closes the dials of each workspace that is gone or does not run (DIAL-4). A provider
// that fails to answer says nothing of the workspace, so its dials stay.
func (s *accessServer) closeStopped(ctx context.Context) {
	dialedTo := map[workspace.Name]bool{}
	for _, d := range s.dials.snapshot() {
		dialedTo[d.workspace] = true
	}
	for name := range dialedTo {
		call, cancel := context.WithTimeout(ctx, s.providerTimeout)
		ws, err := s.workspace.Provider.Get(call, name)
		cancel()
		switch {
		case errors.Is(err, workspace.ErrNotFound), err == nil && ws.Status.Phase != workspace.PhaseRunning:
			s.dials.closeWhere(func(d *dialed) bool { return d.workspace == name })
		case err != nil && ctx.Err() == nil:
			s.log.Warn("a dialed workspace is not read; keeping its dials", "workspace", name, "error", err)
		}
	}
}
