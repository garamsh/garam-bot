package bot_test

import (
	"context"
	"testing"

	tokenclient "github.com/garamsh/garam-bot/api/bot-token/v1alpha1/conformance/client"
	accessclient "github.com/garamsh/garam-bot/api/workspace-access/v1alpha1/conformance/client"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/internal/bot"
)

// tokenClient is the bot's token source as interface 6's client suite drives it.
type tokenClient struct{}

func (tokenClient) Start(ctx context.Context, place tokenclient.Place) (tokenclient.Process, error) {
	key, err := bot.NewKey()
	if err != nil {
		return nil, err
	}
	source, err := bot.NewTokenSource(place.URL, place.TrustFile, place.CredentialFile, key, place.Now, place.Sleep)
	if err != nil {
		return nil, err
	}
	go source.Run(ctx, func(error) {})
	return source, nil
}

// The bot's token source holds interface 6's client rules the suite holds.
func TestTokenSource_PassesInterface6sClientSuite(t *testing.T) {
	tokenclient.Run(t, tokenClient{})
}

// workspaceClient is the bot's workspace as interface 7's client suite drives it.
type workspaceClient struct{}

type workspaceProcess struct{ space *bot.Workspace }

func (p workspaceProcess) Phase() workspace.Phase { return p.space.Status().Phase }

func (workspaceClient) Start(ctx context.Context, place accessclient.Place) (accessclient.Process, error) {
	key, err := bot.NewKey()
	if err != nil {
		return nil, err
	}
	space, err := bot.NewWorkspace(bot.WorkspaceConfig{
		URL: place.URL, TrustFile: place.TrustFile, CredentialFile: place.CredentialFile,
		Attachment: place.Attachment, Key: key, Now: place.Now, Sleep: place.Sleep,
	})
	if err != nil {
		return nil, err
	}
	go space.Run(ctx, func(error) {})
	return workspaceProcess{space}, nil
}

// The bot's workspace holds interface 7's client rules the suite holds.
func TestWorkspace_PassesInterface7sClientSuite(t *testing.T) {
	accessclient.Run(t, workspaceClient{})
}
