package main

// Where a stored row came from. Lane note: nothing here calls a model.

import (
	"os"
)

// wsOrigin is where a work_state row was written from: the columns session_id, tool_use_id and
// origin_project. Any of them may be empty. When session_id is, tool_use_id still finds the
// session in tool_uses once the call has been captured.
type wsOrigin struct{ session, toolUse, project string }

// mcpOrigin replaces whatever the model put in the origin arguments with what Claude Code
// told this process: the tool call id from the request, the session id from the environment.
func mcpOrigin(args map[string]any, meta map[string]any) {
	delete(args, "_session_id")
	delete(args, "_tool_use_id")
	if id := os.Getenv("CLAUDE_CODE_SESSION_ID"); id != "" {
		args["_session_id"] = id
	}
	if id, ok := meta["claudecode/toolUseId"].(string); ok {
		args["_tool_use_id"] = id
	}
}
