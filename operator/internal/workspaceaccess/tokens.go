package workspaceaccess

import (
	"fmt"
	"net/http"
	"time"

	access "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1"
)

// maxTokenLife bounds a session token's life (TOK-1).
const maxTokenLife = time.Hour

// tokens answers the session's model and tool tokens from the issuer, keeping none past the answer
// (TOK-1).
func (s *service) tokens(w http.ResponseWriter, r *http.Request, c caller) error {
	if err := noBody(r); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := s.targetOf(ctx, c)
	if err != nil {
		return err
	}
	model, tools := t.place.Model, t.place.Tools
	if model == nil || len(c.declared.Tools) > 0 && tools == nil || !model.Available(ctx) {
		return errWaitingForGateway
	}
	// The Bot's limit is taken before the first call that reaches the provider (LIMIT-1).
	if err := s.botLimits.take(c.declared.UID); err != nil {
		return err
	}
	if _, err := t.place.Provider.Get(ctx, t.name); err != nil {
		return providerError(err)
	}
	answer := access.SessionTokens{Tools: map[string]access.Token{}}
	if answer.Model, err = model.ModelToken(ctx, c.bot, c.declared.UID); err != nil {
		return fmt.Errorf("obtain the session's model token: %w", err)
	}
	if len(c.declared.Tools) > 0 {
		if answer.Tools, err = tools.ToolTokens(ctx, c.bot, c.declared.UID, c.declared.Tools); err != nil {
			return fmt.Errorf("obtain the session's tool tokens: %w", err)
		}
	}
	life := int64(maxTokenLife / time.Second)
	if answer.Model.Token == "" || answer.Model.ExpiresIn > life || len(answer.Tools) != len(c.declared.Tools) {
		return fmt.Errorf("the issuer answered an empty model token, one past an hour, or not one per tool")
	}
	for _, tool := range c.declared.Tools {
		if token, ok := answer.Tools[tool]; !ok || token.ExpiresIn > life {
			return fmt.Errorf("the issuer answered no token for a tool, or one past an hour")
		}
	}
	writeJSON(w, http.StatusOK, answer)
	return nil
}
