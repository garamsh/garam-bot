package bot

import (
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	daemon "github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

func TestParseControllerBinding_RefusesABindingItCannotSendACredentialTo(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	good := daemon.Binding{Name: "garam", BotTokenURL: "https://127.0.0.1:8445",
		Trust: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))}
	parse := func(b daemon.Binding) error {
		raw, err := json.Marshal(b)
		require.NoError(t, err)
		_, err = parseControllerBinding(raw, t.TempDir())
		return err
	}
	require.NoError(t, parse(good), "the control")
	for name, change := range map[string]func(b *daemon.Binding){
		"a URL not of TLS":               func(b *daemon.Binding) { b.BotTokenURL = "http://127.0.0.1:8445" },
		"a URL with no host":             func(b *daemon.Binding) { b.BotTokenURL = "https:///x" },
		"trust with no certificate":      func(b *daemon.Binding) { b.Trust = "x" },
		"a name that leaves a directory": func(b *daemon.Binding) { b.Name = "../garam" },
	} {
		t.Run(name, func(t *testing.T) {
			b := good
			change(&b)
			assert.Error(t, parse(b))
		})
	}
}
