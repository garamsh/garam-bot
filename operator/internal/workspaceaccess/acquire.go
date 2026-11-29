package workspaceaccess

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	interface8 "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// target is the workspace a caller's attachment names, and where it is made.
type target struct {
	name     workspace.Name
	provider string
	place    Place
	class    Class
}

// targetOf resolves the caller's attachment to its workspace: its class, the provider the class names,
// and the name the Bot's identity gives it, or errUnsupported where the server cannot serve it (WS-1).
func (s *service) targetOf(ctx context.Context, c caller) (target, error) {
	attachment := c.declared.Attachments[c.attachment]
	if attachment.Unsupported != "" {
		return target{}, fmt.Errorf("%w: %s", errUnsupported, attachment.Unsupported)
	}
	class, ok, err := s.cfg.Bots.Class(ctx, c.bot.Namespace, attachment.Class)
	switch {
	case err != nil:
		return target{}, err
	case !ok:
		return target{}, fmt.Errorf("%w: the namespace declares no WorkspaceClass %q", errUnsupported, attachment.Class)
	}
	place, ok := s.cfg.Places[class.Provider]
	if !ok {
		return target{}, fmt.Errorf("%w: the connector runs no %q provider", errUnsupported, class.Provider)
	}
	return target{
		name:     workspaceName(s.cfg.Release, c.bot, c.declared.UID, c.attachment),
		provider: class.Provider, place: place, class: class,
	}, nil
}

// acquire creates, starts or recovers the workspace, and answers its state (WS-1).
func (s *service) acquire(w http.ResponseWriter, r *http.Request, c caller) error {
	if err := noBody(r); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := s.targetOf(ctx, c)
	if err != nil {
		return err
	}
	image, ok := s.cfg.Images[c.declared.Harness]
	if !ok {
		return fmt.Errorf("%w: the connector has no image for the harness %q", errUnsupported, c.declared.Harness)
	}
	// The Bot's limit is taken before the first call that reaches the provider (LIMIT-1).
	if err := s.botLimits.take(c.declared.UID); err != nil {
		return err
	}
	caps, err := t.place.Provider.Capabilities(ctx)
	if err != nil {
		return fmt.Errorf("read the %s provider's capabilities: %w", t.provider, err)
	}
	spec := specOf(image, t.class, t.place)
	if caps.Labels {
		spec.Labels = labelsOf(s.cfg.Release, c.bot, c.declared.UID, c.attachment)
	}
	ws, _, err := t.place.Provider.Create(ctx, t.name, spec)
	if err != nil {
		return providerError(err)
	}
	switch ws.Status.Phase {
	case workspace.PhaseStopped:
		ws, err = t.place.Provider.Start(ctx, t.name)
	case workspace.PhaseFailed:
		// Its workload is made again and its data volume kept, as a stop and a start do.
		if _, err = t.place.Provider.Stop(ctx, t.name, 0); err == nil {
			ws, err = t.place.Provider.Start(ctx, t.name)
		}
	}
	if err != nil {
		return providerError(err)
	}
	return s.writeWorkspace(w, r, c, t, ws)
}

// read answers the workspace's state and takes nothing from the Bot's limit (WS-2).
func (s *service) read(w http.ResponseWriter, r *http.Request, c caller) error {
	ctx := r.Context()
	t, err := s.targetOf(ctx, c)
	if err != nil {
		return err
	}
	ws, err := t.place.Provider.Get(ctx, t.name)
	if err != nil {
		return providerError(err)
	}
	return s.writeWorkspace(w, r, c, t, ws)
}

// writeWorkspace answers ws as interface 7's Workspace, with Retry-After while it is pending (WS-3), and
// the model's trust as its place's issuer answers it now, where CheckTrust takes it (TRUST-1), and the
// tool proxy's where a tool is answered. Until the place holds a view of the Bot's tools it answers
// none, but waits, so a client that reads it once does not run without them.
func (s *service) writeWorkspace(w http.ResponseWriter, r *http.Request, c caller, t target, ws workspace.Workspace) error {
	model := access.Model{BaseURL: t.place.ModelURL}
	if t.place.Model != nil {
		trust, err := t.place.Model.Trust(r.Context())
		if err != nil {
			return fmt.Errorf("read the model gateway's trust: %w", err)
		}
		if err := access.CheckTrust(trust); err != nil {
			return fmt.Errorf("the model gateway's trust is not one TRUST-1 takes: %w", err)
		}
		model.Trust = trust
	}
	held, err := s.toolsOf(r.Context(), c, t)
	if err != nil {
		return err // with ErrToolsNotKnown, 503 waiting_for_gateway with Retry-After, as TOK-1 answers it
	}
	trust := ""
	if t.place.Tools != nil && len(held) > 0 {
		if trust, err = t.place.Tools.ToolTrust(r.Context()); err != nil {
			return fmt.Errorf("read the tool proxy's trust: %w", err)
		}
		if err := access.CheckTrust(trust); err != nil {
			return fmt.Errorf("the tool proxy's trust is not one TRUST-1 takes: %w", err)
		}
	}
	tools := make([]access.Tool, 0, len(held))
	for _, tool := range held {
		answered := access.Tool{
			Name: tool.Name, URL: strings.TrimRight(t.place.ToolProxyURL, "/") + interface8.ToolsPath + tool.Name,
			Trust: trust,
		}
		if tool.Audience != "" {
			answered.Federated = &access.Federated{Audience: tool.Audience}
		}
		tools = append(tools, answered)
	}
	if ws.Status.Phase == workspace.PhasePending {
		retry(w, 0)
	}
	writeJSON(w, http.StatusOK, access.Workspace{
		Attachment: c.attachment, Phase: knownPhase(ws.Status.Phase), Reason: ws.Status.Reason, Model: model, Tools: tools,
	})
	return nil
}

// knownPhase is phase where interface 3 names it, and unknown where it does not: a provider of a later
// release may answer a phase this one cannot read (interface 3 VER-2).
func knownPhase(phase workspace.Phase) workspace.Phase {
	switch phase {
	case workspace.PhasePending, workspace.PhaseRunning, workspace.PhaseStopping, workspace.PhaseStopped, workspace.PhaseFailed:
		return phase
	default:
		return workspace.PhaseUnknown
	}
}

// providerError is interface 3's error as interface 7 answers it (README §Answers and refusals).
func providerError(err error) error {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		return fmt.Errorf("%w: the workspace is not acquired", errNotFound)
	case errors.Is(err, workspace.ErrDeleting):
		return fmt.Errorf("%w: %w", errDeleting, err)
	case errors.Is(err, workspace.ErrNotRunning):
		return fmt.Errorf("%w: %w", errNotRunning, err)
	case errors.Is(err, workspace.ErrInvalid), errors.Is(err, workspace.ErrUnsupported):
		return fmt.Errorf("%w: %w", errUnsupported, err)
	}
	// ErrConflict among them: the server's names are its own, so a conflict is the server's to cure.
	return err
}
