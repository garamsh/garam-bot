package kube_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	proxy "github.com/garamsh/garam-bot/pkg/toolproxy"

	"github.com/garamsh/garam-bot/operator/internal/toolproxy/kube"
	"github.com/garamsh/garam-bot/operator/internal/toolsecret"
)

const namespace = "garam-tool-proxy"

var (
	bot  = proxy.Bot{Namespace: "team-a", Name: "reviewer", UID: "uid-1"}
	held = toolsecret.Bot{Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tools: []toolsecret.Tool{
		{Name: "github", Server: "https://mcp.example.com/mcp", Mode: toolsecret.ModeSecretRef},
		{Name: "deploy", Server: "https://deploy.example.com/mcp", Mode: toolsecret.ModeFederated,
			TokenURL: "https://sts.example.com/token", Audience: "deploy.example.com", Scope: "deploy"},
	}}
)

func toolSecret(t *testing.T, of toolsecret.Bot, credentials map[string]string) *corev1.Secret {
	t.Helper()
	data, err := toolsecret.Encode(of, credentials)
	require.NoError(t, err)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: toolsecret.Name(of.UID), Labels: toolsecret.Labels(of)},
		Data:       data,
	}
}

func TestToolSecrets_AnswersTheBotsToolsAndCredentialsFromItsSecret(t *testing.T) {
	client := fake.NewClientset(toolSecret(t, held, map[string]string{"github": "ghp-token"}))
	s := kube.ToolSecrets{Kube: client, Namespace: namespace}
	github, err := s.Tool(context.Background(), bot, "github")
	require.NoError(t, err)
	assert.Equal(t, proxy.ModeSecretRef, github.Mode)
	assert.Equal(t, "https://mcp.example.com/mcp", github.Server.String())
	deploy, err := s.Tool(context.Background(), bot, "deploy")
	require.NoError(t, err)
	assert.Equal(t, proxy.ModeFederated, deploy.Mode)
	assert.Equal(t, "https://sts.example.com/token", deploy.Federated.TokenURL.String())
	assert.Equal(t, "deploy.example.com", deploy.Federated.Audience)
	assert.Equal(t, "deploy", deploy.Federated.Scope)
	credential, err := s.Credential(context.Background(), bot, "github")
	require.NoError(t, err)
	assert.Equal(t, "ghp-token", credential)
	for _, action := range client.Actions() {
		assert.Equal(t, "get", action.GetVerb(), "the proxy only gets Secrets by name")
		assert.Equal(t, namespace, action.GetNamespace())
	}
}

func TestToolSecrets_AnswersUnknownForNoSecretAnotherBotsOrOneOfAnotherForm(t *testing.T) {
	made := held
	made.UID = "uid-1"
	other := held
	other.Name = "another"
	for name, secret := range map[string]*corev1.Secret{
		"no Secret":                              nil,
		"a Secret of the UID naming another Bot": toolSecret(t, other, map[string]string{"github": "ghp-token"}),
		"a Secret of another form": {
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: toolsecret.Name(bot.UID)},
			Data:       map[string][]byte{"tls.crt": []byte("not a tool Secret")},
		},
		"a Secret of the name in another namespace": func() *corev1.Secret {
			s := toolSecret(t, made, map[string]string{"github": "ghp-token"})
			s.Namespace = "team-a"
			return s
		}(),
	} {
		objects := []runtime.Object{}
		if secret != nil {
			objects = append(objects, secret)
		}
		s := kube.ToolSecrets{Kube: fake.NewClientset(objects...), Namespace: namespace}
		_, err := s.Tool(context.Background(), bot, "github")
		assert.ErrorIs(t, err, proxy.ErrUnknown, name)
		_, err = s.Credential(context.Background(), bot, "github")
		assert.ErrorIs(t, err, proxy.ErrNoCredential, name)
	}
	s := kube.ToolSecrets{Kube: fake.NewClientset(toolSecret(t, made, map[string]string{"github": "ghp-token"})), Namespace: namespace}
	_, err := s.Tool(context.Background(), bot, "github")
	assert.NoError(t, err, "control: the Bot's own Secret in the proxy's namespace")
	_, err = s.Tool(context.Background(), bot, "absent")
	assert.ErrorIs(t, err, proxy.ErrUnknown, "a tool the Secret does not hold")
}

func TestToolSecrets_AnswersNoCredentialForAFederatedToolAndAnErrorForAnUnreadAPIServer(t *testing.T) {
	client := fake.NewClientset(toolSecret(t, held, map[string]string{"github": "ghp-token"}))
	s := kube.ToolSecrets{Kube: client, Namespace: namespace}
	_, err := s.Credential(context.Background(), bot, "deploy")
	assert.ErrorIs(t, err, proxy.ErrNoCredential, "a federated tool holds no credential in its Secret")
	client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the API server is unreachable")
	})
	_, err = s.Tool(context.Background(), bot, "github")
	require.Error(t, err)
	assert.NotErrorIs(t, err, proxy.ErrUnknown, "an unread API server refuses no Bot: the proxy is unavailable")
	_, err = s.Credential(context.Background(), bot, "github")
	require.Error(t, err)
	assert.NotErrorIs(t, err, proxy.ErrNoCredential)
}
