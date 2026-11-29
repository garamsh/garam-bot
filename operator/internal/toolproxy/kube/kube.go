// Package kube is the cluster tool proxy's Place over the tool Secrets in their namespace.
package kube

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

// ToolSecrets reads the tool Secret of a Bot in Namespace, the tool credentials' namespace, by its name,
// for each call: a Bot's whole view at the place is that Secret (operator ADR 0101). It gets Secrets by
// name and lists none. Log takes a tool Secret not of toolsecret's form, by its name and why, never its
// data; nil discards it.
type ToolSecrets struct {
	Kube      kubernetes.Interface
	Namespace string
	Log       *slog.Logger
}

var _ proxy.Place = ToolSecrets{}

// Tool answers bot's tool name and, for a secretRef tool, its credential, both from one reading of the
// Bot's tool Secret: "" where the Secret holds none. It answers proxy.ErrUnknown where no tool Secret
// holds the Bot of bot's namespace, name and UID, or its Secret holds no such tool. A tool Secret not of
// toolsecret's form is answered as none. No error it answers carries a credential.
func (s ToolSecrets) Tool(ctx context.Context, bot proxy.Bot, name string) (proxy.Tool, string, error) {
	held, credentials, err := s.read(ctx, bot)
	if err != nil {
		return proxy.Tool{}, "", err
	}
	at := slices.IndexFunc(held.Tools, func(t toolsecret.Tool) bool { return t.Name == name })
	if at < 0 {
		return proxy.Tool{}, "", proxy.ErrUnknown
	}
	tool, err := toolOf(held.Tools[at])
	if err != nil || tool.Mode != proxy.ModeSecretRef {
		return tool, "", err
	}
	return tool, credentials[name], nil
}

// read answers bot's tool Secret, or proxy.ErrUnknown where none holds the Bot of bot's identity.
func (s ToolSecrets) read(ctx context.Context, bot proxy.Bot) (toolsecret.Bot, map[string]string, error) {
	name := toolsecret.Name(bot.UID)
	if name == "" {
		return toolsecret.Bot{}, nil, proxy.ErrUnknown
	}
	secret, err := s.Kube.CoreV1().Secrets(s.Namespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return toolsecret.Bot{}, nil, proxy.ErrUnknown
	case err != nil:
		return toolsecret.Bot{}, nil, fmt.Errorf("read the tool Secret %s/%s: %w", s.Namespace, name, err)
	}
	held, credentials, err := toolsecret.Decode(secret.Data)
	if err != nil {
		// A Secret of another form names this Bot to no one. Decode's reason names no value it holds.
		if s.Log != nil {
			s.Log.Warn("a tool Secret is not of its form", "secret", s.Namespace+"/"+name, "reason", err.Error())
		}
		return toolsecret.Bot{}, nil, proxy.ErrUnknown
	}
	if held.Namespace != bot.Namespace || held.Name != bot.Name || held.UID != bot.UID {
		// Nor does a Secret of another Bot under the name.
		return toolsecret.Bot{}, nil, proxy.ErrUnknown
	}
	return held, credentials, nil
}

// toolOf is a tool Secret's tool as pkg/toolproxy declares it, or proxy.ErrUnknown where its URLs do
// not parse or its mode is none the manager writes: such a tool is no tool of the Bot's.
func toolOf(t toolsecret.Tool) (proxy.Tool, error) {
	server, err := url.Parse(t.Server)
	if err != nil {
		return proxy.Tool{}, proxy.ErrUnknown
	}
	tool := proxy.Tool{Name: t.Name, Server: server}
	switch t.Mode {
	case toolsecret.ModeSecretRef:
		tool.Mode = proxy.ModeSecretRef
	case toolsecret.ModeFederated:
		tokenURL, err := url.Parse(t.TokenURL)
		if err != nil {
			return proxy.Tool{}, proxy.ErrUnknown
		}
		tool.Mode = proxy.ModeFederated
		tool.Federated = proxy.Federated{TokenURL: tokenURL, Audience: t.Audience, Scope: t.Scope}
	case toolsecret.ModeGaram:
		tool.Mode = proxy.ModeGaram
	default:
		return proxy.Tool{}, proxy.ErrUnknown
	}
	return tool, nil
}
