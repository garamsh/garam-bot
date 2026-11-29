// Package toolsecret is the tool proxy's view of one Bot: the Secret, one per Bot UID in the tool
// proxy's namespace, that holds the Bot's identity, the tools the place lets it use, and each secretRef
// tool's credential (operator ADR 0101). The manager writes it and the tool proxy reads it, so the
// proxy holds no right outside its own namespace.
package toolsecret

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The labels a tool Secret carries, which the manager's deletion sweep reads back as its evidence.
const (
	// LabelToolSecret marks a Secret this package's form holds, with the value "true".
	LabelToolSecret   = "bot.garam.sh/tool-secret"
	LabelBotNamespace = "bot.garam.sh/bot-namespace"
	LabelBotName      = "bot.garam.sh/bot-name"
	LabelBotUID       = "bot.garam.sh/bot-uid"
)

const (
	// namePrefix begins every tool Secret's name, which is followed by the Bot's UID.
	namePrefix = "garam-tools-"
	// DataBot is the data key the Bot's identity and tools are held under, as JSON.
	DataBot = "bot.json"
	// credentialPrefix begins a secretRef tool's data key, which is followed by the tool's name.
	credentialPrefix = "credential-"
	// maxBot bounds the JSON read: a Bot declares at most 64 tools, each of a few URLs.
	maxBot = 256 << 10
)

// The modes a tool Secret names. A tool the place holds unavailable is never written, and a garam tool
// is written so the proxy answers it unsupported (interface 8's ISS-2).
const (
	ModeSecretRef = "secretRef"
	ModeFederated = "federated"
	ModeGaram     = "garam"
)

// uidPattern is a Kubernetes UID's form, which a Secret's name can carry.
var uidPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ErrForm is a Secret that is not of this package's form.
var ErrForm = errors.New("the Secret is not a tool Secret")

// Bot is a Bot as the tool proxy holds it.
type Bot struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	Tools     []Tool `json:"tools"`
}

// Tool is one tool a Bot may use.
type Tool struct {
	Name   string `json:"name"`
	Server string `json:"server"`
	Mode   string `json:"mode"`
	// TokenURL, Audience and Scope are a federated tool's exchange.
	TokenURL string `json:"tokenURL,omitempty"`
	Audience string `json:"audience,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

// Name is the tool Secret of the Bot of uid, or "" where uid cannot name one.
func Name(uid string) string {
	if len(uid) > 128 || !uidPattern.MatchString(uid) {
		return ""
	}
	return namePrefix + uid
}

// Labels are the labels the tool Secret of bot carries.
func Labels(bot Bot) map[string]string {
	return map[string]string{
		LabelToolSecret: "true", LabelBotNamespace: bot.Namespace, LabelBotName: bot.Name, LabelBotUID: bot.UID,
	}
}

// Encode is the data of bot's tool Secret, with each secretRef tool's credential from credentials, by
// tool name. A secretRef tool with no credential is written with none, so the proxy answers its calls
// 503 until the place holds one again (CALL-3). It refuses a credential of no secretRef tool.
func Encode(bot Bot, credentials map[string]string) (map[string][]byte, error) {
	encoded, err := json.Marshal(bot)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{DataBot: encoded}
	written := 0
	for _, tool := range bot.Tools {
		credential, held := credentials[tool.Name]
		if tool.Mode != ModeSecretRef || !held {
			continue
		}
		if credential == "" {
			return nil, fmt.Errorf("the secretRef tool %q's credential is empty", tool.Name)
		}
		data[credentialPrefix+tool.Name] = []byte(credential)
		written++
	}
	if written != len(credentials) {
		return nil, errors.New("a credential names no secretRef tool")
	}
	return data, nil
}

// Decode is the Bot data holds, and each secretRef tool's credential by tool name, or ErrForm. A
// credential the Bot's tools do not name is not answered.
func Decode(data map[string][]byte) (Bot, map[string]string, error) {
	raw := data[DataBot]
	if len(raw) == 0 || len(raw) > maxBot {
		return Bot{}, nil, fmt.Errorf("%w: it holds no %s, or one too long", ErrForm, DataBot)
	}
	var bot Bot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&bot); err != nil {
		return Bot{}, nil, fmt.Errorf("%w: its %s does not parse", ErrForm, DataBot)
	}
	if bot.Namespace == "" || bot.Name == "" || Name(bot.UID) == "" {
		return Bot{}, nil, fmt.Errorf("%w: it names no Bot", ErrForm)
	}
	credentials := map[string]string{}
	for _, tool := range bot.Tools {
		if tool.Mode == ModeSecretRef {
			if credential := strings.TrimSpace(string(data[credentialPrefix+tool.Name])); credential != "" {
				credentials[tool.Name] = credential
			}
		}
	}
	return bot, credentials, nil
}
