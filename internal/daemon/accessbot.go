package daemon

import (
	"slices"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
)

// AccessBot is what interface 7's server reads of a Bot.
type AccessBot struct {
	// UID is the Bot's identity: one made again under its name has another.
	UID         string
	Harness     string
	Attachments []declaration.WorkspaceAttachment
	// Tools reports whether the Bot declares any of permissions.tools. Its permissions.egress is not
	// read: the workspace's egress is the place's for the provider, as the cluster connector gives it.
	Tools bool
}

func (b AccessBot) attachment(name string) (declaration.WorkspaceAttachment, bool) {
	i := slices.IndexFunc(b.Attachments, func(a declaration.WorkspaceAttachment) bool { return a.Name == name })
	if i < 0 {
		return declaration.WorkspaceAttachment{}, false
	}
	return b.Attachments[i], true
}

func (s *service) AccessBot(name string) (AccessBot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.assignedLocked(name) {
		return AccessBot{}, false, nil
	}
	bot, ok := s.objects[v1alpha1.KindBot+"/"+name].value.(*declaration.Bot)
	if !ok {
		return AccessBot{}, false, nil
	}
	uid, held := s.botUIDs[name]
	if !held {
		uid = newUUID()
		s.botUIDs[name] = uid
		if err := s.saveLocked(); err != nil {
			delete(s.botUIDs, name)
			return AccessBot{}, false, err
		}
	}
	return AccessBot{
		UID: uid, Harness: bot.Spec.Agent.Harness, Attachments: slices.Clone(bot.Spec.Workspaces),
		Tools: len(bot.Spec.Permissions.Tools) > 0,
	}, true, nil
}

func (s *service) WorkspaceClass(name string) (declaration.WorkspaceClassSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[v1alpha1.KindWorkspaceClass+"/"+name]
	if !ok {
		return declaration.WorkspaceClassSpec{}, false
	}
	class, ok := o.value.(*declaration.WorkspaceClass)
	if !ok {
		return declaration.WorkspaceClassSpec{}, false
	}
	return class.Spec, true
}

func (s *service) SetProvider(provider v1alpha1.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.providers[provider.Name]; !ok || held != provider {
		s.providers[provider.Name] = provider
		s.changed(v1alpha1.ChangePlace, v1alpha1.ChangePlace)
	}
}
