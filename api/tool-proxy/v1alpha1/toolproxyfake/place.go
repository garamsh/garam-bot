package toolproxyfake

import (
	"maps"
	"sync"
)

// Tool is one tool a bot declares at the place (DECL-1). Federated set is the federated mode, Secret
// set the secretRef mode, whose credential the place holds apart, and neither the garam mode.
type Tool struct {
	Name      string
	Server    string
	Secret    bool
	Federated *Federated
}

// Federated is a federated tool's exchange (FED-1).
type Federated struct {
	TokenURL, Audience, Scope string
}

// Bot is one bot the place holds.
type Bot struct {
	Namespace, Name, UID string
	Tools                map[string]Tool
}

// Place is the reference's place: the bots it holds, by UID, and each secretRef tool's credential.
// Its zero value is ready.
type Place struct {
	mu      sync.Mutex
	bots    map[string]Bot
	secrets map[[2]string]string
}

// Set holds b, replacing the bot of its UID.
func (p *Place) Set(b Bot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bots == nil {
		p.bots = map[string]Bot{}
	}
	b.Tools = maps.Clone(b.Tools)
	p.bots[b.UID] = b
}

// Remove drops the bot of uid, and its credentials.
func (p *Place) Remove(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.bots, uid)
	maps.DeleteFunc(p.secrets, func(key [2]string, _ string) bool { return key[0] == uid })
}

// SetSecret holds value as the credential of uid's tool. Empty removes it.
func (p *Place) SetSecret(uid, tool, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.secrets == nil {
		p.secrets = map[[2]string]string{}
	}
	if value == "" {
		delete(p.secrets, [2]string{uid, tool})
		return
	}
	p.secrets[[2]string{uid, tool}] = value
}

// tool answers the tool of the bot uid names, where the place holds the bot under namespace and name
// and it declares the tool.
func (p *Place) tool(namespace, name, uid, tool string) (Tool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.bots[uid]
	if !ok || b.Namespace != namespace || b.Name != name {
		return Tool{}, false
	}
	t, ok := b.Tools[tool]
	return t, ok
}

// secret answers the credential of uid's tool, where the place holds one.
func (p *Place) secret(uid, tool string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	value, ok := p.secrets[[2]string{uid, tool}]
	return value, ok
}
