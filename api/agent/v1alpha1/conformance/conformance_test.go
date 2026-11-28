package conformance_test

import (
	"encoding/pem"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/agent/v1alpha1/agentfake"
	"github.com/garamsh/garam-bot/api/agent/v1alpha1/conformance"
	"github.com/garamsh/garam-bot/api/agent/v1alpha1/mcpfake"
	gateway "github.com/garamsh/garam-bot/api/model-gateway/v1alpha1"
	"github.com/garamsh/garam-bot/api/model-gateway/v1alpha1/gatewayfake"
)

const token = "conformance-token-0123456789abcdef"

const (
	modelTokenFile = "/run/garam-bot/model/token"
	modelTrustFile = "/run/garam-bot/model/trust.pem"
)

// TestReference runs the suite against the reference adapter, served over HTTP, with interface 5's
// gatewayfake as its model gateway and mcpfake as its two tools, each served over TLS on a certificate
// its trust file holds.
func TestReference(t *testing.T) {
	model, bot := startGateway(t)
	gatewayServer := httptest.NewTLSServer(model)
	t.Cleanup(gatewayServer.Close)
	gatewayRoot := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gatewayServer.Certificate().Raw})
	stub := &mcpfake.Server{}
	stubServer := httptest.NewTLSServer(stub)
	t.Cleanup(stubServer.Close)
	stubRoot := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: stubServer.Certificate().Raw})
	// The workspace's token and trust files, as the bot's process writes them and the harness reads
	// them, each tool's under its own name.
	var (
		mu         sync.Mutex
		modelToken string
		modelTrust = gatewayRoot
		toolFiles  = map[string][]byte{}
	)
	tools := make([]v1alpha1.Tool, 0, 2)
	for _, name := range []string{"memory", "search"} {
		tool := v1alpha1.Tool{
			Name: name, URL: stubServer.URL + "/" + name,
			TokenFile: "/run/garam-bot/tools/" + name + "/token", TrustFile: "/run/garam-bot/tools/" + name + "/trust.pem",
		}
		tools = append(tools, tool)
		toolFiles[tool.TokenFile], toolFiles[tool.TrustFile] = []byte("conformance-initial-"+name), stubRoot
	}
	toolFile := func(tool, suffix string) string { return "/run/garam-bot/tools/" + tool + "/" + suffix }
	files := func(path string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case path == modelTokenFile && modelToken != "":
			return []byte(modelToken + "\n"), nil
		case path == modelTrustFile:
			return modelTrust, nil
		case toolFiles[path] != nil:
			return toolFiles[path], nil
		}
		return nil, os.ErrNotExist
	}
	write := func(token string) error {
		mu.Lock()
		defer mu.Unlock()
		modelToken = token
		return nil
	}
	writeTrust := func(roots []byte) error {
		mu.Lock()
		defer mu.Unlock()
		modelTrust = roots
		return nil
	}
	issued, err := model.Issue(bot)
	if err != nil {
		t.Fatal(err)
	}
	if err := write(issued.Token); err != nil {
		t.Fatal(err)
	}
	adapter := agentfake.New(func() ([]byte, error) { return []byte(token + "\n"), nil }).WithModel(files, nil).
		WithTools(files, nil)
	server := httptest.NewServer(adapter)
	t.Cleanup(server.Close)
	conformance.Run(t, conformance.Subject{
		BaseURL:         server.URL,
		Client:          server.Client(),
		Token:           token,
		Gateway:         model,
		ModelBot:        bot,
		WriteModelToken: write,
		GatewayTrust:    gatewayRoot,
		WriteModelTrust: writeTrust,
		Tools:           stub,
		WriteToolToken: func(tool, token string) error {
			mu.Lock()
			defer mu.Unlock()
			toolFiles[toolFile(tool, "token")] = []byte(token + "\n")
			return nil
		},
		ToolTrust: stubRoot,
		WriteToolTrust: func(tool string, roots []byte) error {
			mu.Lock()
			defer mu.Unlock()
			toolFiles[toolFile(tool, "trust.pem")] = roots
			return nil
		},
		Session: v1alpha1.SessionSpec{
			Instructions: "You are the conformance suite's bot.",
			Model:        v1alpha1.Model{BaseURL: gatewayServer.URL, TokenFile: modelTokenFile, TrustFile: modelTrustFile},
			Tools:        tools,
		},
	})
}

// startGateway serves gatewayfake in front of its stand-in provider, and answers the bot whose token
// the workspace holds.
func startGateway(t *testing.T) (*gatewayfake.Gateway, gateway.TokenRequest) {
	t.Helper()
	provider := httptest.NewServer(&gatewayfake.Provider{})
	t.Cleanup(provider.Close)
	upstream, err := url.Parse(provider.URL)
	if err != nil {
		t.Fatal(err)
	}
	signing, err := gatewayfake.NewSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := gatewayfake.NewSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	model, err := gatewayfake.New(gatewayfake.Config{
		Upstream: upstream, Key: "sk-conformance-provider", SigningKey: signing,
		Credentials: &gatewayfake.Credentials{Key: credentials},
	})
	if err != nil {
		t.Fatal(err)
	}
	return model, gateway.TokenRequest{Namespace: "conformance", Name: "suite", UID: "uid-suite"}
}

// TestReferenceCaller runs the caller suite against the reference caller.
func TestReferenceCaller(t *testing.T) {
	conformance.RunCaller(t, conformance.ReferenceCaller{})
}
