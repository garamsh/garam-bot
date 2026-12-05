package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const echoCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hello"}}}`

func TestHandler(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("right-token\n"), 0o600))
	var logged bytes.Buffer
	server := httptest.NewTLSServer(handler("/mcp", file, slog.New(slog.NewJSONHandler(&logged, nil))))
	t.Cleanup(server.Close)
	call := func(path, authorization string) (int, string) {
		request, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(echoCall))
		require.NoError(t, err)
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		response, err := server.Client().Do(request)
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		return response.StatusCode, string(body)
	}

	status, body := call("/mcp", "Bearer right-token")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `"text":"hello"`)
	for name, authorization := range map[string]string{
		"no header": "", "another token": "Bearer wrong-token", "another scheme": "Basic right-token",
	} {
		status, body = call("/mcp", authorization)
		assert.Equal(t, http.StatusUnauthorized, status, name)
		assert.NotContains(t, body, "hello", name)
	}
	status, _ = call("/other", "Bearer right-token")
	assert.Equal(t, http.StatusNotFound, status)

	// The file is read on each request, so a replaced token takes over.
	require.NoError(t, os.WriteFile(file, []byte("next-token"), 0o600))
	status, _ = call("/mcp", "Bearer right-token")
	assert.Equal(t, http.StatusUnauthorized, status)
	status, _ = call("/mcp", "Bearer next-token")
	assert.Equal(t, http.StatusOK, status)

	server.Close()
	assert.Contains(t, logged.String(), `"path":"/mcp","method":"tools/call","outcome":"OK"`)
	assert.Contains(t, logged.String(), `"path":"/mcp","method":"POST","outcome":"unauthorized"`)
	assert.NotContains(t, logged.String(), "-token")
}

func TestRun_RefusesAnEmptyTokenFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("\n"), 0o600))
	err := run(options{path: "/mcp", certFile: "cert", keyFile: "key", tokenFile: file}, slog.New(slog.DiscardHandler))
	assert.ErrorContains(t, err, "the token file is empty")
}

func TestRun_RefusesTLSFlagsThatDisagreeWithTheMode(t *testing.T) {
	for name, c := range map[string]struct {
		options options
		refusal string
	}{
		"no certificate":          {options{path: "/mcp", tokenFile: "token"}, "required without --plain-http"},
		"plain with certificate":  {options{path: "/mcp", tokenFile: "token", plainHTTP: true, certFile: "cert"}, "takes neither"},
		"plain with key":          {options{path: "/mcp", tokenFile: "token", plainHTTP: true, keyFile: "key"}, "takes neither"},
		"plain, token file unset": {options{path: "/mcp", plainHTTP: true}, "--token-file is required"},
	} {
		assert.ErrorContains(t, run(c.options, slog.New(slog.DiscardHandler)), c.refusal, name)
	}
}
