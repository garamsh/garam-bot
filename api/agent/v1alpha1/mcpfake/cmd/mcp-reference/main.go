// Command mcp-reference serves mcpfake's MCP server, its one tool echo, at one path, to callers that
// carry the bearer token of --token-file. It serves HTTPS, or with --plain-http HTTP for a place where
// TLS ends in front of it. It is a tool to try a tool proxy against: it logs each request's path,
// method and outcome, and never a token.
package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/garamsh/garam-bot/api/agent/v1alpha1/mcpfake"
	toolproxy "github.com/garamsh/garam-bot/api/tool-proxy/v1alpha1"
)

type options struct {
	address, path, certFile, keyFile, tokenFile string
	plainHTTP                                   bool
}

func main() {
	var o options
	flag.StringVar(&o.address, "listen-address", ":8443", "the address the server listens on")
	flag.BoolVar(&o.plainHTTP, "plain-http", false,
		"serve HTTP and no TLS, for a place where TLS ends in front of this server; takes no certificate")
	flag.StringVar(&o.path, "path", "/mcp", "the path the MCP server is served at")
	flag.StringVar(&o.certFile, "tls-cert-file", "", "the serving certificate's chain, PEM, read at start")
	flag.StringVar(&o.keyFile, "tls-key-file", "", "the serving certificate's key, PEM, read at start")
	flag.StringVar(&o.tokenFile, "token-file", "", "the file of the bearer token a caller carries, read on each request")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(o, log); err != nil {
		log.Error("mcp-reference stopped", "error", err)
		os.Exit(1)
	}
}

func run(o options, log *slog.Logger) error {
	if o.tokenFile == "" || !strings.HasPrefix(o.path, "/") {
		return errors.New("--token-file is required, and --path begins with /")
	}
	if o.plainHTTP && (o.certFile != "" || o.keyFile != "") {
		return errors.New("--plain-http takes neither --tls-cert-file nor --tls-key-file")
	}
	if !o.plainHTTP && (o.certFile == "" || o.keyFile == "") {
		return errors.New("--tls-cert-file and --tls-key-file are required without --plain-http")
	}
	if _, err := readToken(o.tokenFile); err != nil {
		return err
	}
	server := &http.Server{
		Addr: o.address, Handler: handler(o.path, o.tokenFile, log),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
	}
	log.Info("serving", "address", o.address, "path", o.path, "plainHTTP", o.plainHTTP)
	if o.plainHTTP {
		return server.ListenAndServe()
	}
	return server.ListenAndServeTLS(o.certFile, o.keyFile)
}

// readToken answers the token file holds, without the space around it, and refuses an empty one.
func readToken(file string) (string, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read the token file: %w", err)
	}
	token := string(bytes.TrimSpace(content))
	if token == "" {
		return "", errors.New("the token file is empty")
	}
	return token, nil
}

// handler serves mcpfake at path to a caller carrying tokenFile's token, and logs each request once.
func handler(path, tokenFile string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, outcome := r.Method, ""
		defer func() { log.Info("request", "path", r.URL.Path, "method", method, "outcome", outcome) }()
		token, err := readToken(tokenFile)
		if err != nil {
			outcome = "token file unreadable"
			http.Error(w, outcome, http.StatusInternalServerError)
			return
		}
		// Digests, so the comparison takes the same time whatever the caller's token is.
		got, want := sha256.Sum256([]byte(toolproxy.BearerToken(r.Header.Get("Authorization")))), sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			outcome = "unauthorized"
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, outcome, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != path {
			outcome = "not found"
			http.NotFound(w, r)
			return
		}
		// A server of its own for each request, since mcpfake keeps every request it takes, token
		// included.
		server := &mcpfake.Server{}
		answered := httptest.NewRecorder()
		server.ServeHTTP(answered, r)
		if taken := server.Requests(); taken[0].Method != "" {
			method = taken[0].Method
		}
		outcome = http.StatusText(answered.Code)
		for name, values := range answered.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answered.Code)
		_, _ = w.Write(answered.Body.Bytes())
	})
}
