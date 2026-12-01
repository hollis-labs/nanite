package hookengine

import "maps"

// ClaudeTools are Claude Code's tool names and Nanite's equivalents. Several
// Claude names may map to one Nanite tool (Edit and MultiEdit to edit_file).
var ClaudeTools = map[string]string{
	"Bash": "bash", "Read": "read_file", "Write": "write_file", "Edit": "edit_file", "MultiEdit": "edit_file",
	"Glob": "find_files", "Grep": "search_files", "LS": "list_dir", "TodoWrite": "todo_write", "Task": "subtask",
}

// claudeName is the Claude name a hook sees for each Nanite tool.
var claudeName = map[string]string{
	"bash": "Bash", "read_file": "Read", "write_file": "Write", "edit_file": "Edit",
	"find_files": "Glob", "search_files": "Grep", "list_dir": "LS", "todo_write": "TodoWrite", "subtask": "Task",
}

// inputKeys renames a Nanite tool's input fields to Claude's, for the tools
// whose fields differ (Claude's file tools say file_path, old_string and
// new_string). Fields not listed keep their names.
var inputKeys = map[string]map[string]string{
	"read_file":  {"path": "file_path"},
	"write_file": {"path": "file_path"},
	"edit_file":  {"path": "file_path", "old": "old_string", "new": "new_string"},
}

// ClaudeName is the name hooks see and matchers match for a Nanite tool:
// Claude's name where Nanite has an equivalent, else Nanite's own (an MCP
// tool's mcp__server__tool is the same in both).
func ClaudeName(tool string) string {
	if n, ok := claudeName[tool]; ok {
		return n
	}
	return tool
}

// ClaudeInput is a Nanite tool's input as a hook sees it, in Claude's field
// names. It does not change in.
func ClaudeInput(tool string, in map[string]any) map[string]any {
	return rename(in, inputKeys[tool])
}

// NaniteInput turns a hook's updatedInput, in Claude's field names, back
// into the Nanite tool's.
func NaniteInput(tool string, in map[string]any) map[string]any {
	back := map[string]string{}
	for k, v := range inputKeys[tool] {
		back[v] = k
	}
	return rename(in, back)
}

// rename returns in with the keys in keys renamed. If a renamed key lands on
// a name in already holds (a rewritten input with both path and file_path),
// the renamed one wins, so the result does not depend on map order.
func rename(in map[string]any, keys map[string]string) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	if len(keys) == 0 {
		return maps.Clone(in)
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if _, ok := keys[k]; !ok {
			out[k] = v
		}
	}
	for k, v := range in {
		if n, ok := keys[k]; ok {
			out[n] = v
		}
	}
	return out
}

// PermissionMode is a Nanite permission mode in Claude's words, for the
// permission_mode a hook gets.
func PermissionMode(mode string) string {
	switch mode {
	case "accept-edits":
		return "acceptEdits"
	case "yolo":
		return "bypassPermissions"
	case "":
		return "default"
	}
	return mode
}
