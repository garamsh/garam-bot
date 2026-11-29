package workspaceaccess

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

// maxTokensBody bounds the session tokens call's body: a subject of MaxSubjectBytes for each of the
// 64 tools a Bot may declare, and their names.
const maxTokensBody = 64*access.MaxSubjectBytes + 64<<10

// toolsOf answers the tools WS-1 answers the caller at t, by name. Where the place has a tool issuer,
// they are the tools it holds available that the Bot declares, less a federated tool of an audience of
// the place's own (TOK-1). Where it has none, they are each tool the Bot declares, for which TOK-1
// waits. A Bot that declares none has none, and its place is not asked.
func (s *service) toolsOf(ctx context.Context, c caller, t target) ([]PlaceTool, error) {
	if len(c.declared.Tools) == 0 {
		return nil, nil
	}
	if t.place.Tools == nil {
		tools := make([]PlaceTool, 0, len(c.declared.Tools))
		for _, name := range slices.Sorted(slices.Values(c.declared.Tools)) {
			tools = append(tools, PlaceTool{Name: name})
		}
		return tools, nil
	}
	held, err := t.place.Tools.Tools(ctx, c.bot, c.declared.UID)
	if err != nil {
		return nil, fmt.Errorf("read the Bot's tools at its tool proxy: %w", err)
	}
	own, err := s.ownAudiences(ctx)
	if err != nil {
		return nil, err
	}
	tools := make([]PlaceTool, 0, len(held))
	for _, tool := range held {
		if slices.Contains(c.declared.Tools, tool.Name) && (tool.Audience == "" || !own[tool.Audience]) {
			tools = append(tools, tool)
		}
	}
	slices.SortFunc(tools, func(a, b PlaceTool) int { return cmp.Compare(a.Name, b.Name) })
	return tools, nil
}

// ownAudiences are the audiences a service of the place's own accepts: this server's, the place's
// others', and the API server's issuer, which its --api-audiences default to (TOK-1).
func (s *service) ownAudiences(ctx context.Context) (map[string]bool, error) {
	issuer, err := s.credentials.issuerURL(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the API server's issuer: %w", err)
	}
	own := map[string]bool{s.cfg.Audience: true, issuer: true}
	for _, audience := range s.cfg.PlaceAudiences {
		own[audience] = true
	}
	return own, nil
}

// tokensRequest reads the session tokens call's body: none, {} or TokensRequest, each subject naming a
// tool and holding a token (TOK-1, T-2).
func tokensRequest(r *http.Request) (access.TokensRequest, error) {
	read, err := io.ReadAll(io.LimitReader(r.Body, maxTokensBody+1))
	if err != nil || len(read) > maxTokensBody {
		return access.TokensRequest{}, fmt.Errorf("%w: the body could not be read, or is too long", errInvalid)
	}
	var request access.TokensRequest
	if len(bytes.TrimSpace(read)) > 0 {
		if err := decodeWhole(bytes.NewReader(read), &request); err != nil {
			return access.TokensRequest{}, fmt.Errorf("%w: the body is no TokensRequest", errInvalid)
		}
	}
	for name, subject := range request.Subjects {
		if name == "" || subject == "" {
			return access.TokensRequest{}, fmt.Errorf("%w: a subject names no tool or holds no token", errInvalid)
		}
	}
	return request, nil
}

// checkSubjects refuses a subject for a tool tools does not name federated, and one that is not the
// caller's own token for the tool's audience: a token of that audience alone, bound to the caller's own
// Pod, as its credential is (TOK-1). No error carries a subject.
func (s *service) checkSubjects(ctx context.Context, c caller, tools []PlaceTool, subjects map[string]string) error {
	for name, raw := range subjects {
		at := slices.IndexFunc(tools, func(t PlaceTool) bool { return t.Name == name })
		if at < 0 || tools[at].Audience == "" {
			return fmt.Errorf("%w: a subject for %q, which the answer names no federated tool", errInvalid, name)
		}
		held, err := s.credentials.subject(ctx, raw, tools[at].Audience)
		if err != nil {
			return fmt.Errorf("%w: the subject for %q: %w", errInvalid, name, err)
		}
		if held.bot != c.bot || held.pod.Name != c.instance.name || held.pod.UID != c.instance.pod {
			return fmt.Errorf("%w: the subject for %q names another workload than the call's", errInvalid, name)
		}
	}
	return nil
}
