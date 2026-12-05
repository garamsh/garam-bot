package mvmdworkspace

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"
	"google.golang.org/protobuf/types/known/durationpb"
)

// mvmd starts no Machine until its client arms the node's fencing deadline, and stops every
// Machine when it passes. The length is how long Machines outlive the provider.
const (
	deadlineLength = time.Hour
	renewEvery     = 10 * time.Minute
)

// renew moves the node's deadline to deadlineLength from now.
func (p *Provider) renew(ctx context.Context) error {
	held, err := p.client.InspectDeadline(ctx, &mvmd.InspectDeadlineRequest{})
	if err != nil {
		return fmt.Errorf("inspect the fencing deadline: %v", err)
	}
	if _, err := p.client.RenewDeadline(ctx, &mvmd.RenewDeadlineRequest{
		Length:        durationpb.New(deadlineLength),
		RenewalNumber: held.GetStatus().GetLastRenewalNumber() + 1,
	}); err != nil {
		return fmt.Errorf("renew the fencing deadline: %v", err)
	}

	return nil
}

// keepDeadline renews the deadline now and every interval until ctx ends.
func (p *Provider) keepDeadline(ctx context.Context, interval time.Duration) {
	defer close(p.done)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if err := p.renew(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "mvmdworkspace: the Machines stop if the deadline passes", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
