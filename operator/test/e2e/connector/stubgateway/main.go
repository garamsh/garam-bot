// Command stubgateway is the model gateway the connector's end-to-end suite puts where a provider would
// be: it speaks enough of the Anthropic Messages API for Claude Code to finish one task with no model,
// and it records the bearer token each request carried, which GET /seen answers as JSON. It runs in a
// container beside the kind cluster and is built for that run alone; no release carries it.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
)

// answer is the one line the stand-in model says.
const answer = "e2e: the task is done"

// The names of the Messages API's JSON the stand-in repeats.
const (
	text        = "text"
	typeMessage = "message"
	keyInput    = "input_tokens"
	keyOutput   = "output_tokens"
	keyIndex    = "index"
	keyType     = "type"
	keyUsage    = "usage"
	endTurn     = "end_turn"
)

type seen struct {
	Path          string `json:"path"`
	Authorization string `json:"authorization"`
	APIKey        string `json:"apiKey"`
}

type gateway struct {
	mu   sync.Mutex
	seen []seen
}

func main() {
	listen := ":8080"
	if len(os.Args) > 1 {
		listen = os.Args[1]
	}
	g := &gateway{}
	log.Printf("stubgateway listening at %s", listen)
	log.Fatal(http.ListenAndServe(listen, g)) //nolint:gosec // a test stand-in with no secret
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/seen":
		g.mu.Lock()
		defer g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.seen)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		g.mu.Lock()
		g.seen = append(g.seen, seen{
			Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), APIKey: r.Header.Get("x-api-key"),
		})
		g.mu.Unlock()
		g.message(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (g *gateway) message(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stream bool `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	blocks := []map[string]any{{keyType: text, text: answer}}
	usage := map[string]any{keyInput: 1, keyOutput: 1}
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_stub", keyType: typeMessage, "role": "assistant", "model": "stub",
			"content": blocks, "stop_reason": endTurn, keyUsage: usage,
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event(w, "message_start", map[string]any{keyType: "message_start", "message": map[string]any{
		"id": "msg_stub", keyType: typeMessage, "role": "assistant", "model": "stub", "content": []any{}, keyUsage: usage,
	}})
	event(w, "content_block_start", map[string]any{
		keyType: "content_block_start", keyIndex: 0, "content_block": map[string]any{keyType: text, text: ""},
	})
	event(w, "content_block_delta", map[string]any{
		keyType: "content_block_delta", keyIndex: 0, "delta": map[string]any{keyType: "text_delta", text: answer},
	})
	event(w, "content_block_stop", map[string]any{keyType: "content_block_stop", keyIndex: 0})
	event(w, "message_delta", map[string]any{
		keyType: "message_delta", "delta": map[string]any{"stop_reason": endTurn}, "usage": map[string]any{keyOutput: 1},
	})
	event(w, "message_stop", map[string]any{keyType: "message_stop"})
}

func event(w http.ResponseWriter, name string, data any) {
	raw, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
