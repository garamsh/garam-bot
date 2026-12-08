package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// The labels of a Bot's attachment's workspace, where the provider keeps labels.
const (
	labelBot        = "bot.garam.sh/bot-name"
	labelBotUID     = "bot.garam.sh/bot-uid"
	labelAttachment = "bot.garam.sh/attachment"
)

// maxFilesBody bounds a write's body: 64 KiB of content in base64, and its paths and members.
const maxFilesBody = 4 * access.MaxContentBytes

// target is the workspace a caller's attachment names, and what it is made from.
type target struct {
	name  workspace.Name
	class string
	spec  declaration.WorkspaceClassSpec
}

func unsupported(reason string) error {
	return refuse(http.StatusUnprocessableEntity, access.CodeUnsupported, reason)
}

// targetOf resolves the caller's attachment to its workspace, named from the place, the Bot's
// identity and the attachment, or refuses one the server cannot serve (WS-1).
func (s *accessServer) targetOf(c caller) (target, error) {
	attachment, _ := c.bot.attachment(c.attachment)
	switch {
	case attachment.Template == nil:
		return target{}, unsupported("the daemon serves no Workspace by reference")
	case attachment.Template.Lifetime != declaration.LifetimeBot:
		return target{}, unsupported("the daemon serves the Bot lifetime alone")
	}
	class, ok := c.place.WorkspaceClass(attachment.Template.Class)
	switch {
	case !ok:
		return target{}, unsupported(fmt.Sprintf("the place declares no WorkspaceClass %q", attachment.Template.Class))
	case class.Provider != s.workspace.Name:
		return target{}, unsupported(fmt.Sprintf("the daemon runs no %q provider", class.Provider))
	}
	sum := sha256.Sum256([]byte(c.place.Place().ID + "/" + c.name + "/" + c.bot.UID + "/" + c.attachment))
	prefix := namePrefix
	if s.workspace.Isolated != nil && !c.bot.Egress {
		prefix = isolatedNamePrefix
	}
	return target{name: workspace.Name(prefix + hex.EncodeToString(sum[:])[:40]), class: attachment.Template.Class, spec: class}, nil
}

// acquire creates, starts or recovers the workspace, and answers its state (WS-1).
func (s *accessServer) acquire(w http.ResponseWriter, r *http.Request, c caller) error {
	if err := takesNoBody(r); err != nil {
		return err
	}
	t, err := s.targetOf(c)
	if err != nil {
		return err
	}
	image, ok := s.workspace.Images[c.bot.Harness]
	if !ok {
		return unsupported(fmt.Sprintf("the daemon has no image for the harness %q", c.bot.Harness))
	}
	if err := s.takeBot(c); err != nil {
		return err
	}
	ctx := r.Context()
	if s.workspace.Isolated != nil {
		if err := s.dropOtherRoute(ctx, c, t.name); err != nil {
			return err
		}
	}
	provider := s.workspace.Provider
	caps, err := provider.Capabilities(ctx)
	if err != nil {
		return fmt.Errorf("read the provider's capabilities: %w", err)
	}
	spec := workspace.Spec{
		Image: image,
		Resources: workspace.Resources{
			CPU:         uint32(max(0, (t.spec.Resources.CPU.MilliValue()+999)/1000)), //nolint:gosec // a class's CPUs fit
			MemoryBytes: bytesOf(t.spec.Resources.Memory),
			DiskBytes:   bytesOf(t.spec.Resources.Disk),
		},
		Ports: []uint16{agent.Port},
	}
	if caps.Labels {
		spec.Labels = map[string]string{labelBot: c.name, labelBotUID: c.bot.UID, labelAttachment: c.attachment}
	}
	if caps.Egress && c.bot.Egress {
		// The Bot's declared hosts are resolved to the prefixes the place's rule allows and written
		// as the workspace's egress (NET-1). A host that does not resolve waits: the daemon retries
		// it, and the condition says so. A Bot whose every declared host is outside the place's rule
		// acquires nothing: a workspace with no rule would have the whole place network, wider than
		// the Bot declared.
		rules, unresolved, err := c.place.EgressRules(c.name)
		switch {
		case err != nil:
			return waiting("the daemon cannot resolve the bot's egress hosts: " + err.Error())
		case len(unresolved) > 0:
			return waiting("the daemon cannot resolve every host the bot declares: " + strings.Join(unresolved, ", "))
		case len(rules) == 0:
			return waiting("every host the bot declares is outside the place's network rule")
		}
		spec.Egress = rules
	}
	ws, _, err := provider.Create(ctx, t.name, spec)
	if err != nil {
		return providerError(err)
	}
	switch ws.Status.Phase {
	case workspace.PhaseStopped:
		ws, err = provider.Start(ctx, t.name)
	case workspace.PhaseFailed:
		// Its workload is made again and its data volume kept, as a stop and a start do.
		if _, err = provider.Stop(ctx, t.name, 0); err == nil {
			ws, err = provider.Start(ctx, t.name)
		}
	}
	if err != nil {
		return providerError(err)
	}
	return s.writeWorkspace(w, c, t, ws)
}

func bytesOf(q resource.Quantity) uint64 {
	return uint64(max(0, q.Value())) //nolint:gosec // not negative
}

// read answers the workspace's state and takes nothing from the Bot's limit (WS-2).
func (s *accessServer) read(w http.ResponseWriter, r *http.Request, c caller) error {
	t, err := s.targetOf(c)
	if err != nil {
		return err
	}
	ws, err := s.workspace.Provider.Get(r.Context(), t.name)
	if err != nil {
		return providerError(err)
	}
	return s.writeWorkspace(w, c, t, ws)
}

// writeWorkspace records ws in the place and answers it. The daemon links no model gateway, so the
// answer names no model URL, and no tool proxy, so it holds no view of a Bot's tools: a Bot that
// declares any waits (WS-1).
func (s *accessServer) writeWorkspace(w http.ResponseWriter, c caller, t target, ws workspace.Workspace) error {
	phase := knownPhase(ws.Status.Phase)
	if err := c.place.PutWorkspace(v1alpha1.Workspace{
		Name: string(t.name), Provider: s.workspace.Name, Class: t.class, Phase: string(phase), Reason: ws.Status.Reason,
		For: v1alpha1.Ref{Kind: v1alpha1.KindBot, Name: c.name},
	}); err != nil {
		return err
	}
	if c.bot.Tools {
		return waiting("the place holds no view of the bot's tools")
	}
	if phase == workspace.PhasePending {
		retryAfter(w, 0)
	}
	w.Header().Set("Cache-Control", "no-store")
	answer(w, http.StatusOK, access.Workspace{
		Attachment: c.attachment, Phase: phase, Reason: ws.Status.Reason, Tools: []access.Tool{},
	})
	return nil
}

func waiting(why string) error {
	r := refuse(http.StatusServiceUnavailable, access.CodeWaitingForGateway, why)
	r.retry = time.Second
	return r
}

// knownPhase is phase where interface 3 names it, and unknown where it does not (interface 3 VER-2).
func knownPhase(phase workspace.Phase) workspace.Phase {
	switch phase {
	case workspace.PhasePending, workspace.PhaseRunning, workspace.PhaseStopping, workspace.PhaseStopped, workspace.PhaseFailed:
		return phase
	default:
		return workspace.PhaseUnknown
	}
}

// providerError is interface 3's error as interface 7 answers it.
func providerError(err error) error {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		return refuse(http.StatusNotFound, access.CodeNotFound, "the workspace is not acquired")
	case errors.Is(err, workspace.ErrDeleting):
		r := refuse(http.StatusConflict, access.CodeDeleting, "the workspace is being deleted")
		r.retry = time.Second
		return r
	case errors.Is(err, workspace.ErrNotRunning):
		return refuse(http.StatusConflict, access.CodeNotRunning, "the workspace does not run")
	case errors.Is(err, workspace.ErrInvalid), errors.Is(err, workspace.ErrUnsupported):
		return unsupported(err.Error())
	}
	// ErrConflict among them: the server's names are its own, so a conflict is the server's to cure.
	return err
}

// files writes the body's files, in order, under the token directory, through interface 3's
// WriteFile, which follows no link (FILE-1).
func (s *accessServer) files(w http.ResponseWriter, r *http.Request, c caller) error {
	tooLarge := refuse(http.StatusRequestEntityTooLarge, access.CodeInvalid, "a write carries 64 KiB of content at most")
	var body access.Files
	err := decodeWhole(http.MaxBytesReader(w, r.Body, maxFilesBody), &body)
	switch _, over := errors.AsType[*http.MaxBytesError](err); {
	case over:
		return tooLarge
	case err != nil:
		return refuse(http.StatusBadRequest, access.CodeInvalid, "the body is not Files")
	case len(body.Files) == 0 || len(body.Files) > access.MaxFiles:
		return refuse(http.StatusBadRequest, access.CodeInvalid, fmt.Sprintf("a write carries 1 to %d files", access.MaxFiles))
	}
	size := 0
	for _, f := range body.Files {
		if err := access.CheckTokenPath(f.Path); err != nil {
			return refuse(http.StatusBadRequest, access.CodeInvalid, err.Error())
		}
		size += len(f.Content)
	}
	if size > access.MaxContentBytes {
		return tooLarge
	}
	t, err := s.targetOf(c)
	if err != nil {
		return err
	}
	if err := s.takeBot(c); err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.running(ctx, t); err != nil {
		return err
	}
	for _, f := range body.Files {
		err := s.workspace.Provider.WriteFile(ctx, t.name, f.Path, f.Content)
		if err == nil {
			continue
		}
		failed := providerError(err)
		if errors.Is(err, workspace.ErrInvalid) {
			// The path passed CheckTokenPath, so the provider refused a link on it.
			failed = refuse(http.StatusBadRequest, access.CodeInvalid, "the path passes through a link")
		}
		if refused, ok := errors.AsType[*accessRefusal](failed); ok {
			refused.path = f.Path
			return refused
		}
		r := refuse(http.StatusServiceUnavailable, access.CodeTemporarilyUnavailable, "the server cannot answer now")
		r.path, r.cause = f.Path, err
		return r
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// running refuses a workspace that is not acquired or does not run.
func (s *accessServer) running(ctx context.Context, t target) error {
	ws, err := s.workspace.Provider.Get(ctx, t.name)
	if err != nil {
		return providerError(err)
	}
	if ws.Status.Phase != workspace.PhaseRunning {
		return providerError(workspace.ErrNotRunning)
	}
	return nil
}

// tokens answers waiting_for_gateway for an acquired workspace: the daemon has no issuer of session
// tokens (TOK-1).
func (s *accessServer) tokens(w http.ResponseWriter, r *http.Request, c caller) error {
	var body access.TokensRequest
	if err := optionalBody(http.MaxBytesReader(w, r.Body, maxFilesBody), &body); err != nil {
		return refuse(http.StatusBadRequest, access.CodeInvalid, "the body is not what the call takes")
	}
	// No tool of the daemon's is federated, so no subject is one it takes.
	if len(body.Subjects) > 0 {
		return refuse(http.StatusBadRequest, access.CodeInvalid, "the call takes no subject for these tools")
	}
	t, err := s.targetOf(c)
	if err != nil {
		return err
	}
	// Nothing here reaches an issuer, so the call takes nothing from the Bot's limit (LIMIT-1).
	if err := s.spentBot(c); err != nil {
		return err
	}
	if _, err := s.workspace.Provider.Get(r.Context(), t.name); err != nil {
		return providerError(err)
	}
	return waiting("the place has no issuer of session tokens")
}
