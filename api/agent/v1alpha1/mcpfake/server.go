// Package mcpfake is an MCP server stub over MCP's Streamable HTTP transport, for the agent
// interface's conformance suite (TOOL-1, TOOL-2) and the tool proxy's: one server per path, each
// offering the one tool echo. It records every request it takes, its path, the bearer token it
// carries and its JSON-RPC method, so a test can tell which server a harness reached with which token.
package mcpfake

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

// maxBody bounds a request's body.
const maxBody = 1 << 20

// Request is one request the server took.
type Request struct {
	// Path is the request's URL path, which names the server.
	Path string
	// Token is the bearer token of its Authorization header, "" where it carries none.
	Token string
	// Method is its JSON-RPC method, "" for a request with no body.
	Method string
}

// Server serves MCP servers at every path. Its zero value is ready.
type Server struct {
	mu       sync.Mutex
	requests []Request
}

// Requests answers every request taken, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// message is a JSON-RPC request or notification.
type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string `json:"protocolVersion"`
		Arguments       struct {
			Text string `json:"text"`
		} `json:"arguments"`
	} `json:"params"`
}

// ServeHTTP answers initialize, tools/list and tools/call of echo, takes notifications, and answers
// GET 405, as a server that offers no stream of its own does.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	taken := Request{Path: r.URL.Path, Token: token}
	if r.Method != http.MethodPost {
		s.record(taken)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	var m message
	if err == nil {
		err = json.Unmarshal(body, &m)
	}
	taken.Method = m.Method
	s.record(taken)
	if err != nil {
		http.Error(w, "not a JSON-RPC message", http.StatusBadRequest)
		return
	}
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch m.Method {
	case "initialize":
		version := m.Params.ProtocolVersion
		if version == "" {
			version = "2025-06-18"
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mcpfake", "version": "0"},
		}
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{
			"name": "echo", "description": "Answers its text.",
			"inputSchema": map[string]any{
				"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}},
			},
		}}}
	case "tools/call":
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": m.Params.Arguments.Text}}}
	default:
		answer(w, map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{
			"code": -32601, "message": "method not found",
		}})
		return
	}
	answer(w, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
}

func (s *Server) record(r Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r)
}

func answer(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
