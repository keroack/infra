// Package hook is the program Codex runs before a tool call and when a session resumes after
// compaction. Codex loads no path-scoped rules itself, so the program gives the model the
// project's rules for the files a call touches, once a session. It decides nothing about a call.
package hook

import (
	"encoding/json"
	"fmt"
	"io"
)

// Call is what Codex's event says the agent is about to do.
type Call struct {
	Session string
	// Compacted marks a session that resumed after its context was compacted: no tool runs.
	Compacted bool
	// Cwd resolves the relative paths a command or a patch names.
	Cwd     string
	Command string
	// Paths are the files a patch writes.
	Paths []string
}

// Request is one run: the harness the wiring names, the project root, the user's state
// directory for session records and the environment the harness started the program with.
type Request struct {
	Harness string
	Root    string
	State   string
	Getenv  func(string) string
}

// Run reads one event and writes the rules the call's files need, if any. It fails open: an
// event it cannot read or an internal error answers nothing, with a note on stderr. Grok runs
// Codex's project hooks through its compatibility scanning and loads Claude Code's rules itself,
// so under Grok it answers nothing.
func Run(request Request, stdin io.Reader, stdout, stderr io.Writer) error {
	if request.Harness != "codex" {
		return fmt.Errorf("unknown harness: %s", request.Harness)
	}
	if request.Getenv("GROK_HOOK_EVENT") != "" {
		return nil
	}
	var event map[string]any
	if err := json.NewDecoder(io.LimitReader(stdin, 8<<20)).Decode(&event); err != nil {
		_, _ = fmt.Fprintf(stderr, "keroack hook: unreadable event, no rules loaded: %v\n", err)
		return nil
	}
	call, ok := read(event)
	if !ok {
		return nil
	}
	context, err := loadRules(request, call)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "keroack hook: no rules loaded: %v\n", err)
	}
	if context == "" {
		return nil
	}
	_, err = stdout.Write(answer(context))
	return err
}
