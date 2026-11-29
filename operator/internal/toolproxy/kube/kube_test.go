package kube_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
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

// The test's tools and credential.
const (
	githubTool  = "github"
	githubToken = "ghp-token"
)

const namespace = "garam-tool-proxy"

var (
	bot  = proxy.Bot{Namespace: "team-a", Name: "reviewer", UID: "uid-1"}
	held = toolsecret.Bot{Namespace: bot.Namespace, Name: bot.Name, UID: bot.UID, Tools: []toolsecret.Tool{
		{Name: githubTool, Server: "https://mcp.example.com/mcp", Mode: toolsecret.ModeSecretRef},
		{Name: "deploy", Server: "https://deploy.example.com/mcp", Mode: toolsecret.ModeFederated,
			TokenURL: "https://sts.example.com/token", Audience: "deploy.example.com", Scope: "deploy"},
	}}
)

func toolSecret(t *testing.T, of toolsecret.Bot, credentials map[string]string) *corev1.Secret {
	t.Helper()
	data, err := toolsecret.Encode(of, credentials)
	require.NoError(t, err)
	return &corev1.Secret{
		Namespace: namespace, Name: toolsecret.Name(of.UID), Labels: toolsecret.Labels(of),
		Data: data,
	}
}

func TestToolSecrets_AnswersTheBotsToolsAndCredentialsFromItsSecret(t *testing.T) {
	client := fake.NewClientset(toolSecret(t, held, map[string]string{githubTool: githubToken}))
	s := kube.ToolSecrets{Kube: client, Namespace: namespace}
	github, credential, err := s.Tool(context.Background(), bot, githubTool)
	require.NoError(t, err)
	assert.Equal(t, proxy.ModeSecretRef, github.Mode)
	assert.Equal(t, "https://mcp.example.com/mcp", github.Server.String())
	assert.Equal(t, githubToken, credential)
	deploy, none, err := s.Tool(context.Background(), bot, "deploy")
	require.NoError(t, err)
	assert.Empty(t, none, "a federated tool is answered with no credential")
	assert.Equal(t, proxy.ModeFederated, deploy.Mode)
	assert.Equal(t, "https://sts.example.com/token", deploy.Federated.TokenURL.String())
	assert.Equal(t, "deploy.example.com", deploy.Federated.Audience)
	assert.Equal(t, "deploy", deploy.Federated.Scope)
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
		"a Secret of the UID naming another Bot": toolSecret(t, other, map[string]string{githubTool: githubToken}),
		"a Secret of the UID naming the Bot's name under another UID": func() *corev1.Secret {
			recreated := held
			recreated.UID = "uid-2"
			s := toolSecret(t, recreated, map[string]string{githubTool: githubToken})
			s.Name = toolsecret.Name(bot.UID)
			return s
		}(),
		"a Secret of another form": {
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: toolsecret.Name(bot.UID)},
			Data:       map[string][]byte{"tls.crt": []byte("not a tool Secret")},
		},
		"a Secret of the name in another namespace": func() *corev1.Secret {
			s := toolSecret(t, made, map[string]string{githubTool: githubToken})
			s.Namespace = "team-a"
			return s
		}(),
	} {
		objects := []runtime.Object{}
		if secret != nil {
			objects = append(objects, secret)
		}
		s := kube.ToolSecrets{Kube: fake.NewClientset(objects...), Namespace: namespace}
		_, credential, err := s.Tool(context.Background(), bot, githubTool)
		assert.ErrorIs(t, err, proxy.ErrUnknown, name)
		assert.Empty(t, credential, name)
	}
	s := kube.ToolSecrets{Kube: fake.NewClientset(toolSecret(t, made, map[string]string{githubTool: githubToken})), Namespace: namespace}
	_, _, err := s.Tool(context.Background(), bot, githubTool)
	assert.NoError(t, err, "control: the Bot's own Secret in the proxy's namespace")
	_, _, err = s.Tool(context.Background(), bot, "absent")
	assert.ErrorIs(t, err, proxy.ErrUnknown, "a tool the Secret does not hold")
}

func TestToolSecrets_AnswersNoCredentialWhereTheSecretHoldsNoneAndAnErrorForAnUnreadAPIServer(t *testing.T) {
	client := fake.NewClientset(toolSecret(t, held, map[string]string{}))
	s := kube.ToolSecrets{Kube: client, Namespace: namespace}
	github, credential, err := s.Tool(context.Background(), bot, githubTool)
	require.NoError(t, err)
	assert.Equal(t, proxy.ModeSecretRef, github.Mode)
	assert.Empty(t, credential, "a secretRef tool whose Secret holds no credential")
	client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the API server is unreachable")
	})
	_, credential, err = s.Tool(context.Background(), bot, githubTool)
	require.Error(t, err)
	assert.NotErrorIs(t, err, proxy.ErrUnknown, "an unread API server refuses no Bot: the proxy is unavailable")
	assert.Empty(t, credential)
}

func TestToolSecrets_LogsASecretOfAnotherFormByItsNameAndWhyAlone(t *testing.T) {
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	malformed := &corev1.Secret{
		Namespace: namespace, Name: toolsecret.Name(bot.UID),
		Data: map[string][]byte{
			toolsecret.DataBot: []byte(`{"namespace":"team-a","name":"reviewer","uid":"uid-1","token":"` + githubToken + `"}`),
		},
	}
	s := kube.ToolSecrets{Kube: fake.NewClientset(malformed), Namespace: namespace, Log: log}
	_, _, err := s.Tool(context.Background(), bot, githubTool)
	require.ErrorIs(t, err, proxy.ErrUnknown)
	assert.Contains(t, logged.String(), namespace+"/"+toolsecret.Name(bot.UID), "the Secret is named")
	assert.Contains(t, logged.String(), "does not parse", "why it is refused")
	assert.NotContains(t, logged.String(), githubToken, "no value the Secret holds")

	logged.Reset()
	other := held
	other.Name = "another"
	s.Kube = fake.NewClientset(toolSecret(t, other, map[string]string{githubTool: githubToken}))
	_, _, err = s.Tool(context.Background(), bot, githubTool)
	require.ErrorIs(t, err, proxy.ErrUnknown)
	assert.Empty(t, logged.String(), "control: a Secret of its form, of another Bot, is no malformed one")
}

func TestToolSecrets_AnswersUnknownForAToolOfAURLThatDoesNotParseOrOfNoModeTheManagerWrites(t *testing.T) {
	for name, tool := range map[string]string{
		"a server that does not parse":    `{"name":"github","server":"https://mcp.example.com/%zz","mode":"secretRef"}`,
		"a token URL that does not parse": `{"name":"github","server":"https://mcp.example.com/mcp","mode":"federated","tokenURL":"https://sts.example.com/%zz"}`,
		"no mode the manager writes":      `{"name":"github","server":"https://mcp.example.com/mcp","mode":"basic"}`,
		"control: a secretRef tool":       `{"name":"github","server":"https://mcp.example.com/mcp","mode":"secretRef"}`,
	} {
		secret := &corev1.Secret{
			Namespace: namespace, Name: toolsecret.Name(bot.UID),
			Data: map[string][]byte{toolsecret.DataBot: []byte(
				`{"namespace":"team-a","name":"reviewer","uid":"uid-1","tools":[` + tool + `]}`)},
		}
		s := kube.ToolSecrets{Kube: fake.NewClientset(secret), Namespace: namespace}
		_, _, err := s.Tool(context.Background(), bot, githubTool)
		if strings.HasPrefix(name, "control") {
			assert.NoError(t, err, name)
			continue
		}
		assert.ErrorIs(t, err, proxy.ErrUnknown, name)
	}
}
