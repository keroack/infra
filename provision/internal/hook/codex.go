package hook

import (
	"encoding/json"
	"regexp"
	"strings"
)

var patchFile = regexp.MustCompile(`(?m)^\*\*\* (?:Add|Update|Delete) File: (.+)$|^\*\*\* Move to: (.+)$`)

// read is the call a Codex event describes: a command, a patch's files, or a session resumed
// after compaction, which re-arms its rules; false for an event that needs none.
func read(event map[string]any) (Call, bool) {
	session := text(event["session_id"])
	switch text(event["hook_event_name"]) {
	case "SessionStart":
		return Call{Session: session, Compacted: true}, text(event["source"]) == "compact"
	case "PreToolUse":
		call := Call{Session: session, Cwd: text(event["cwd"])}
		command := text(object(event["tool_input"])["command"])
		if text(event["tool_name"]) != "apply_patch" {
			call.Command = command
			return call, true
		}
		for _, match := range patchFile.FindAllStringSubmatch(command, -1) {
			call.Paths = append(call.Paths, strings.TrimSpace(match[1]+match[2]))
		}
		return call, true
	}
	return Call{}, false
}

// answer is the hookSpecificOutput form Codex reads: the rules as additional context.
func answer(context string) []byte {
	type specific struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	}
	output, _ := json.Marshal(struct {
		HookSpecificOutput specific `json:"hookSpecificOutput"`
	}{specific{"PreToolUse", context}})
	return append(output, '\n')
}

func text(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		words := make([]string, 0, len(value))
		for _, word := range value {
			words = append(words, text(word))
		}
		return strings.Join(words, " ")
	}
	return ""
}

func object(value any) map[string]any {
	found, _ := value.(map[string]any)
	return found
}
