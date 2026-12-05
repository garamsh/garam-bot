package bot

import (
	"context"
	"sync"
)

// Drain is a Bot's flag to stop after the task in hand. While it is set the driver takes no new
// message, and the task in hand runs to its end; clearing it resumes. The zero value is clear, and a
// Drain is safe for use by several goroutines.
//
// A message is done with before its task's end is reported, and for an Inbox that removes it. A Mailbox
// cannot commit it then: garam acknowledges only by the cursor of a poll, which goes on to take a
// message. So the last message done while the flag is set is acknowledged once polling resumes, and
// where the process ends first, as a stop after the current task ends it, garam hands it out again and
// its task runs a second time.
//
// TODO(pm): have the Mailbox acknowledge a done message by garam's
// POST /bots/{bot}/mailbox/ack?cursor= (garam#2185, ADR-0205 of garam), which claims no message.
type Drain struct {
	mu      sync.Mutex
	set     bool
	changed chan struct{}
}

// Set sets or clears the flag.
func (d *Drain) Set(set bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.set == set {
		return
	}
	d.set = set
	if d.changed != nil {
		close(d.changed)
		d.changed = nil
	}
}

// state answers the flag, and a channel closed at its next change.
func (d *Drain) state() (bool, <-chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.changed == nil {
		d.changed = make(chan struct{})
	}
	return d.set, d.changed
}

// next asks source for a message once the flag is clear. A call under way when the flag is set is
// ended, and made again once it is clear. A message the source answers all the same is in hand.
func (d *Drain) next(ctx context.Context, source MessageSource) (Message, error) {
	for {
		set, changed := d.state()
		if set {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return Message{}, ctx.Err()
			}
		}
		call, cancel := context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			select {
			case <-changed:
				cancel()
			case <-call.Done():
			}
		}()
		m, err := source.Next(call)
		drained := call.Err() != nil && ctx.Err() == nil
		cancel()
		<-watched
		if err != nil && drained {
			continue
		}
		return m, err
	}
}
