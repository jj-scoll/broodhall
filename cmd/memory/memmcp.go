// Parts of this file are adapted from claude-mem (https://github.com/thedotmack/claude-mem):
// the MCP tool names, arguments and input schemas. The descriptions were rewritten.
// From src/servers/mcp-server.ts.
// SPDX-FileCopyrightText: Copyright 2026 Alex Newman
// SPDX-License-Identifier: MIT AND Apache-2.0
// Modified: rewritten in Go and changed for broodhall. See NOTICE.

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// MCP stdio server for memory. JSON-RPC 2.0, one message per line. The eight
// DB-backed tools are forwarded to the daemon's unix socket (POST /tool/{name}); the three
// smart_* tools run locally in this process.

const (
	mcpDefaultVersion = "2025-06-18"
	mcpMemdBudget     = 2 * time.Second // whole round trip to memory, dial included
	mcpMaxLine        = 16 << 20
	mcpMaxReply       = 4 << 20
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// mcpSmart are the tools served in-process rather than by memory.
var mcpSmart = map[string]func(map[string]any) (string, error){
	"smart_search":  smartSearch,
	"smart_outline": smartOutline,
	"smart_unfold":  smartUnfold,
}

// memMCP serves MCP over in/out until in reaches EOF and returns the process exit code.
// sock is memory's unix socket path.
func memMCP(in io.Reader, out io.Writer, sock string) int {
	client := &http.Client{
		Timeout: mcpMemdBudget,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return memdDial(ctx, sock)
			},
			DisableKeepAlives: true,
		},
	}
	r := bufio.NewReaderSize(in, 64<<10)
	enc := json.NewEncoder(out)
	for {
		line, err := readMCPLine(r)
		if len(bytes.TrimSpace(line)) > 0 {
			if resp := mcpHandle(client, line); resp != nil {
				if werr := enc.Encode(resp); werr != nil {
					return 1
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0
			}
			fmt.Fprintln(os.Stderr, "mcp: read:", err)
			return 1
		}
	}
}

// readMCPLine reads one line, discarding any excess past mcpMaxLine (the oversize line is
// returned truncated and so fails to parse, which answers with a parse error).
func readMCPLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(line) < mcpMaxLine {
			line = append(line, chunk...)
		}
		if err != nil || !isPrefix {
			return line, err
		}
	}
}

func mcpHandle(client *http.Client, line []byte) *mcpResponse {
	var req mcpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return &mcpResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcpError{-32700, "parse error"}}
	}
	if len(req.ID) == 0 { // notification: no reply
		return nil
	}
	resp := &mcpResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = mcpDefaultVersion
		}
		resp.Result = map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "memory", "version": mcpServerVersion()},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": mcpTools}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &mcpError{-32602, "invalid params"}
			break
		}
		if !mcpKnownTool(p.Name) {
			resp.Error = &mcpError{-32602, "unknown tool: " + p.Name}
			break
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		if p.Name == "work_state_write" {
			mcpOrigin(p.Arguments, p.Meta)
		}
		text, isErr := mcpCall(client, p.Name, p.Arguments)
		resp.Result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}
	default:
		resp.Error = &mcpError{-32601, "method not found: " + req.Method}
	}
	return resp
}

func mcpKnownTool(name string) bool {
	for _, t := range mcpTools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// mcpCall runs one tool and returns its text; isError is true for every non-200 memory
// status and for any failure to reach memory.
func mcpCall(client *http.Client, name string, args map[string]any) (text string, isErr bool) {
	if fn, ok := mcpSmart[name]; ok {
		out, err := fn(args)
		if err != nil {
			return err.Error(), true
		}
		return out, false
	}
	// memory runs in its own directory: tell it which checkout this client is in.
	cwd, _ := os.Getwd()
	if dir := memdProjectDir(cwd); dir != "" {
		if args["cwd"] == nil {
			args["cwd"] = dir
		}
		if name == "session_start_context" && args["project"] == nil && args["projects"] == nil {
			args["project"] = projectKey(dir)
		}
	}
	body, err := json.Marshal(args)
	if err != nil {
		return "Error: arguments are not JSON-encodable: " + err.Error(), true
	}
	req, err := http.NewRequest(http.MethodPost, "http://memory/tool/"+name, bytes.NewReader(body))
	if err != nil {
		return "Error: " + err.Error(), true
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		why, _, _ := memdDiagnose(memdDir())
		return "Error: memory is not reachable (" + mcpShortErr(err) + "): " + why +
			". The next Claude Code session starts it.", true
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, mcpMaxReply))
	if err != nil {
		return "Error: memory reply failed (" + mcpShortErr(err) + ")", true
	}
	return string(b), resp.StatusCode != http.StatusOK
}

func mcpShortErr(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out after " + mcpMemdBudget.String()
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		return oe.Err.Error()
	}
	return strings.TrimSpace(err.Error())
}

// mcpTools: names, descriptions and input schemas.
var mcpTools = []mcpTool{
	{"search", `Look up past work by text. Answers with one line per hit (ID, date, time, type, title), not the records: pick IDs and read them with get_observations, or see their surroundings with timeline. Searches notes and session summaries (prompts with type="prompts" or "all"); when no note matches, it searches the raw transcripts and lists sessions to open with read_session.`,
		json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Words or text to find"},"limit":{"type":"number","description":"Most hits to show (default 20)"},"project":{"type":"string","description":"Only this project"},"projectId":{"type":"string","description":"Accepted; has no effect"},"platformSource":{"type":"string","description":"Agent platform; notes here are all from claude"},"type":{"type":"string","description":"observations, sessions, prompts or all (default: observations and sessions). Any other value filters by observation type."},"obs_type":{"type":"string","description":"Observation types to keep, comma-separated (bugfix, feature, ...)"},"dateStart":{"type":"string","description":"Earliest date (ISO)"},"dateEnd":{"type":"string","description":"Latest date (ISO)"},"offset":{"type":"number","description":"Hits to skip"},"orderBy":{"type":"string","description":"date_desc or date_asc (default: best match, or newest first without a query)"},"source":{"type":"string","description":"notes or raw (transcripts only); default notes, then raw when none match. Raw matches whole words, \"quoted phrases\" together; an empty query lists the newest sessions."},"branch":{"type":"string","description":"Raw search: exact git branch"},"model":{"type":"string","description":"Raw search: text in the session's model name, e.g. opus"}},"additionalProperties":true}`)},
	{"timeline", "Show what came before and after one point: an anchor (observation ID, S<n> session summary, or ISO timestamp), or the best hit of a query. Give one of the two. One line per record, in time order, prompts included.",
		json.RawMessage(`{"type":"object","properties":{"anchor":{"type":["number","string"],"description":"Observation ID, S<n>, or ISO timestamp"},"query":{"type":"string","description":"Text whose best hit is the anchor"},"depth_before":{"type":"number","description":"Records before the anchor (default 10)"},"depth_after":{"type":"number","description":"Records after the anchor (default 10)"},"project":{"type":"string","description":"Only this project"},"projectId":{"type":"string","description":"Accepted; has no effect"}},"additionalProperties":true}`)},
	{"get_observations", "Read records in full by ID, as found with search or timeline. A number is an observation; S<n> is a session or compaction summary. Also takes orderBy (date_asc; newest first otherwise), limit and project.",
		json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":["number","string"]},"description":"Observation IDs and S<n> IDs"},"projectId":{"type":"string","description":"Accepted; has no effect"}},"required":["ids"],"additionalProperties":true}`)},
	{"get_tool_uses", "The stored input and output of particular tool calls, for when a note's summary is not enough. Payloads can be large, so ask only for the IDs you need; at most 5 are shown per call, and anything cut is marked.",
		json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":["number","string"]},"description":"Tool call numbers or tool_use_id strings"},"limit":{"type":"number","description":"Most calls to match (default 20)"},"project":{"type":"string","description":"Only this project"},"contentSessionId":{"type":"string","description":"Only calls of this session"}},"required":["ids"],"additionalProperties":true}`)},
	{"read_session", "One session's conversation in order, secrets masked: prompts, replies, and tool calls with their input and the start of their output. Get the session ID from search. Page long sessions with offset and limit.",
		json.RawMessage(`{"type":"object","properties":{"session_id":{"type":"string","description":"From a raw search hit"},"offset":{"type":"number","description":"Items to skip (default 0)"},"limit":{"type":"number","description":"Items per page (default 40, at most 200)"}},"required":["session_id"],"additionalProperties":true}`)},
	{"work_state_read", "The stored to-dos and list state: everything open, or one list. includeClosed=true adds done and dropped items and closed lists.",
		json.RawMessage(`{"type":"object","properties":{"list":{"type":"string","description":"Only this list"},"includeClosed":{"type":"boolean","description":"Also show finished work"}},"additionalProperties":false}`)},
	{"work_state_write", `Add one entry to a named list of to-dos and state that lasts across sessions; open work is shown when a session starts. For a to-do, fields is {"task": "<name>", "status": "todo" | "doing" | "done" | "dropped"} plus any details. Without "task", the keys are state of the list: last write wins, null removes a key, "status": "done" closes the list. Lists "facts" (this project) and "user-facts" (all projects) hold lasting facts. The reply shows what is still open.`,
		json.RawMessage(`{"type":"object","properties":{"list":{"type":"string","description":"List name, e.g. \"release\""},"fields":{"type":"object","description":"Keys to set. \"task\" makes it a to-do item; null clears a key.","additionalProperties":{"type":["string","number","boolean","null"]}}},"required":["list","fields"],"additionalProperties":false}`)},
	{"save_memory", "Save a note for later sessions: a decision, a correction, a handoff, any lasting fact. Search first to avoid a duplicate.",
		json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"The note"},"title":{"type":"string","description":"Short title"},"project":{"type":"string","description":"Project to file it under (default: the current checkout)"},"metadata":{"type":"object","additionalProperties":true,"description":"Accepted; not stored"}},"required":["text"],"additionalProperties":false}`)},
	{"session_start_context", "The text the SessionStart hook would inject for a project. Needs project or projects.",
		json.RawMessage(`{"type":"object","properties":{"project":{"type":"string","description":"Project name"},"projects":{"oneOf":[{"type":"array","items":{"type":"string"}},{"type":"string"}],"description":"Several projects (array or comma-separated); the last is the main one"},"platformSource":{"type":"string","description":"Accepted; has no effect"},"full":{"type":"boolean","description":"Accepted; has no effect"},"colors":{"type":"boolean","description":"Accepted; has no effect"}},"additionalProperties":false}`)},
	{"smart_search", "Find code by symbol name, path or text across source files. Lists matching symbols with file and line, outlines of their files, and other files that mention the term.",
		json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Symbol name, path part or text"},"path":{"type":"string","description":"Directory to search (default: the current one)"},"max_results":{"type":"number","description":"Most matches to list (default 20)"},"file_pattern":{"type":"string","description":"Only paths containing this text, e.g. \".go\""}},"required":["query"]}`)},
	{"smart_unfold", "The full source of one function, class or method, with its doc comment. Names come from smart_outline or smart_search.",
		json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string","description":"Source file"},"symbol_name":{"type":"string","description":"Function, class or method"}},"required":["file_path","symbol_name"]}`)},
	{"smart_outline", "One file's imports and symbols with line numbers and signatures, bodies left out. Much cheaper than reading the file.",
		json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string","description":"Source file"}},"required":["file_path"]}`)},
}
