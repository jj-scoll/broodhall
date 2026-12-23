//go:build contract

package contract

// A stand-in for the Messages API on 127.0.0.1. It plays the tool calls a script chooses and
// keeps every request body, which is everything the "model" was shown.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const dummyKey = "sk-ant-contract-test-not-a-key"

type toolCall struct {
	name  string
	input map[string]any
}

func bash(command string) toolCall {
	return toolCall{"Bash", map[string]any{"command": command, "description": "contract test"}}
}

// script returns the tool calls for the next assistant turn; none ends the session.
// turn counts the assistant turns already in the conversation, and body is the request.
type script func(turn int, body []byte) []toolCall

type toolResult struct {
	text    string
	isError bool
}

type standIn struct {
	*httptest.Server
	script script

	mu      sync.Mutex
	bodies  [][]byte
	results map[string]toolResult // by tool_use id
	probes  int
	// problems are requests that should never have been made.
	problems []string
}

func newStandIn(t *testing.T, s script) *standIn {
	t.Helper()
	api := &standIn{script: s, results: map[string]toolResult{}}
	api.Server = httptest.NewServer(http.HandlerFunc(api.serve)) // listens on 127.0.0.1
	t.Cleanup(api.Close)
	return api
}

// id is the tool_use id of the nth call (from 0) in assistant turn turn.
func id(turn, n int) string { return fmt.Sprintf("toolu_%02d_%02d", turn, n) }

func (a *standIn) problem(format string, args ...any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.problems = append(a.problems, fmt.Sprintf(format, args...))
}

func (a *standIn) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/probe":
		a.mu.Lock()
		a.probes++
		a.mu.Unlock()
		io.WriteString(w, "probe-reached\n")
		return
	case strings.HasPrefix(r.URL.Path, "/no-release/"):
		a.problem("a plugin launcher tried to download a release: %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	if key := r.Header.Get("x-api-key"); key != "" && key != dummyKey || r.Header.Get("authorization") != "" {
		a.problem("%s %s carried a credential that is not the test's dummy key", r.Method, r.URL.Path)
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		writeJSON(w, map[string]any{"input_tokens": 10}) // count_tokens and reachability checks
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Tools    []any  `json:"tools"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		a.problem("a Messages request this stand-in cannot read: %v", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	turn := 0
	a.mu.Lock()
	a.bodies = append(a.bodies, body)
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			turn++
		}
		var blocks []struct {
			Type    string          `json:"type"`
			ID      string          `json:"tool_use_id"`
			Content json.RawMessage `json:"content"`
			IsError bool            `json:"is_error"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue // a plain string
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				a.results[b.ID] = toolResult{textOf(b.Content), b.IsError}
			}
		}
	}
	a.mu.Unlock()

	var calls []toolCall
	if len(req.Tools) > 0 { // a request without tools is a side call, not the main loop
		calls = a.script(turn, body)
	}
	reply(w, req.Model, req.Stream, turn, calls)
}

// textOf flattens a tool_result's content, which is a string or a list of blocks.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		b.WriteString(bl.Text)
	}
	return b.String()
}

func (a *standIn) sawInAnyRequest(s string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, b := range a.bodies {
		if bytes.Contains(b, []byte(s)) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("content-type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// reply writes one assistant message, streamed or whole.
func reply(w http.ResponseWriter, model string, stream bool, turn int, calls []toolCall) {
	blocks := []map[string]any{{"type": "text", "text": "ok"}}
	stop := "end_turn"
	if len(calls) > 0 {
		blocks, stop = nil, "tool_use"
		for n, c := range calls {
			blocks = append(blocks, map[string]any{"type": "tool_use", "id": id(turn, n), "name": c.name, "input": c.input})
		}
	}
	msg := map[string]any{"id": fmt.Sprintf("msg_%02d", turn), "type": "message", "role": "assistant",
		"model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}
	if !stream {
		msg["content"], msg["stop_reason"] = blocks, stop
		writeJSON(w, msg)
		return
	}
	w.Header().Set("content-type", "text/event-stream")
	event := func(kind string, data map[string]any) {
		data["type"] = kind
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
	}
	event("message_start", map[string]any{"message": msg})
	for i, b := range blocks {
		start := map[string]any{"type": "text", "text": ""}
		delta := map[string]any{"type": "text_delta", "text": b["text"]}
		if b["type"] == "tool_use" {
			input, _ := json.Marshal(b["input"])
			start = map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
		}
		event("content_block_start", map[string]any{"index": i, "content_block": start})
		event("content_block_delta", map[string]any{"index": i, "delta": delta})
		event("content_block_stop", map[string]any{"index": i})
	}
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 5}})
	event("message_stop", map[string]any{})
}
