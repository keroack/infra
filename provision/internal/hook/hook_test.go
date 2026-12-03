package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Events in each harness's documented shape (harness-hooks.md cites each field): Codex
// hooks.md:480-494,655-689,758-775; Grok 10-hooks.md:276-290 with event.rs's snake_case aliases.
const (
	codexBash    = `{"session_id":"c1","hook_event_name":"PreToolUse","cwd":%q,"tool_name":"Bash","tool_input":{"command":%q}}`
	codexPatch   = `{"session_id":"c1","hook_event_name":"PreToolUse","cwd":%q,"tool_name":"apply_patch","tool_input":{"command":%q}}`
	codexCompact = `{"session_id":"c1","hook_event_name":"SessionStart","source":"compact"}`
	grokShell    = `{"sessionId":"g1","session_id":"g1","hookEventName":"PreToolUse","hook_event_name":"PreToolUse","toolName":"run_terminal_command","tool_name":"run_terminal_command","toolInput":{"command":%q},"tool_input":{"command":%q}}`
)

// event fills each %q of an event with the JSON string of a value.
func event(format string, values ...any) string {
	var out strings.Builder
	for _, value := range values {
		index := strings.Index(format, "%q")
		encoded, _ := json.Marshal(value)
		out.WriteString(format[:index])
		out.Write(encoded)
		format = format[index+2:]
	}
	out.WriteString(format)
	return out.String()
}

func run(t *testing.T, harness, input string, env map[string]string, root, state string) map[string]any {
	t.Helper()
	var stdout, stderr bytes.Buffer
	request := Request{Harness: harness, Root: root, State: state, Getenv: func(name string) string { return env[name] }}
	if err := Run(request, strings.NewReader(input), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() == 0 {
		return nil
	}
	var answer map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		t.Fatalf("answer %q: %v", stdout.String(), err)
	}
	return answer
}

// The hook gives Codex the project's rules and decides nothing: it neither denies nor asks before
// any call, a secret file's read, a listing of the environment or a push included.
func TestTheHookRefusesNoCall(t *testing.T) {
	root := t.TempDir()
	for name, input := range map[string]string{
		"reads a secret":       event(codexBash, root, "cat .secret"),
		"patches a secret":     event(codexPatch, root, "*** Begin Patch\n*** Update File: .secret\n@@\n-a\n+b\n*** End Patch\n"),
		"lists the env":        event(codexBash, root, "printenv"),
		"pushes":               event(codexBash, root, "git push origin main"),
		"runs billable tests":  event(codexBash, root, "flutter test --tags billable"),
		"sleeps long":          event(codexBash, root, "sleep 120"),
		"under grok, anything": event(grokShell, "git push", "git push"),
	} {
		env := map[string]string{}
		if strings.HasPrefix(name, "under grok") {
			env["GROK_HOOK_EVENT"] = "PreToolUse"
		}
		answer := run(t, "codex", input, env, root, t.TempDir())
		specific, ok := answer["hookSpecificOutput"].(map[string]any)
		if (answer != nil && !ok) || (ok && specific["permissionDecision"] != nil) {
			t.Errorf("%s: %v", name, answer)
		}
	}
}

// Codex reads the project's rules for the files a call touches once a session, and again after
// the session's context was compacted.
func TestCodexReadsTheRulesForTheFilesACallTouchesOnceASession(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	rules := filepath.Join(root, ".agents", "rules")
	if err := os.MkdirAll(rules, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"python.md": "---\ndescription: Python.\ntrigger: glob\nglobs: \"**/*.py\"\npaths:\n  - \"**/*.py\"\n---\n\n# Python conventions\n\nType everything.\n",
		"dart.md":   "---\npaths: \"**/*.dart, pubspec.yaml\"\n---\n\nDart conventions.\n",
	} {
		if err := os.WriteFile(filepath.Join(rules, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	context := func(input string) string {
		answer := run(t, "codex", input, nil, root, state)
		if answer == nil {
			return ""
		}
		return answer["hookSpecificOutput"].(map[string]any)["additionalContext"].(string)
	}
	patch := event(codexPatch, root, "*** Begin Patch\n*** Add File: tools/new.py\n+x = 1\n*** End Patch\n")
	if got := context(patch); !strings.Contains(got, "rule python") || !strings.Contains(got, "Type everything.") || strings.Contains(got, "Dart") {
		t.Fatalf("first patch context %q", got)
	}
	if got := context(event(codexBash, root, "sed -n '1,20p' tools/other.py")); got != "" {
		t.Fatalf("a rule loaded twice: %q", got)
	}
	if got := context(event(codexBash, root, "cat pubspec.yaml")); !strings.Contains(got, "Dart conventions.") {
		t.Fatalf("single-file read context %q", got)
	}
	if got := context(event(codexBash, root, "cat lib/a.dart lib/b.dart")); got != "" {
		t.Fatalf("a two-file read loaded rules: %q", got)
	}
	run(t, "codex", codexCompact, nil, root, state)
	if got := context(event(codexBash, root, "head -n 5 tools/x.py")); !strings.Contains(got, "Type everything.") {
		t.Fatalf("after compaction context %q", got)
	}
	// A push reads no file: no rules load.
	if got := context(event(codexBash, root, "git push")); got != "" {
		t.Fatalf("push context %q", got)
	}
}

func TestUnreadableEventsAnswerNothing(t *testing.T) {
	var stdout, stderr bytes.Buffer
	request := Request{Harness: "codex", Root: t.TempDir(), State: t.TempDir(), Getenv: func(string) string { return "" }}
	if err := Run(request, strings.NewReader("not json"), &stdout, &stderr); err != nil || stdout.Len() != 0 || stderr.Len() == 0 {
		t.Fatalf("stdout %q stderr %q err %v", stdout.String(), stderr.String(), err)
	}
	// Only Codex loads its rules through the hook; the harnesses that wired it for the guard alone
	// run it no more.
	for _, harness := range []string{"cursor", "claude", "qwen", "antigravity", "grok"} {
		if err := Run(Request{Harness: harness, Getenv: request.Getenv}, strings.NewReader("{}"), &stdout, &stderr); err == nil {
			t.Errorf("harness %s was accepted", harness)
		}
	}
}

func TestSingleFileReadsAreTheOnesClaudeCodeCounts(t *testing.T) {
	for command, want := range map[string][]string{
		"cat README.md":            {"README.md"},
		"nl -ba tools/x.py":        {"tools/x.py"},
		"head -n 20 a.py":          {"a.py"},
		"tail -c 100 'a b.py'":     {"a b.py"},
		"sed -n '1,9p' a.py":       {"a.py"},
		"grep -n def a.py":         {"a.py"},
		"rg -e def -- a.py":        {"a.py"},
		"cat a.py b.py":            nil,
		"cat a.py | head":          nil,
		"cat $(ls)":                nil,
		"grep -rn def .":           {"."},
		"python a.py":              nil,
		"cat \"a.py\" > other.txt": nil,
	} {
		if got := readsOneFile(command); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", command, got, want)
		}
	}
}

func TestRuleGlobs(t *testing.T) {
	for glob, cases := range map[string]map[string]bool{
		"**/*.py":              {"a.py": true, "tools/x/a.py": true, "a.pyc": false},
		"**/android/**/*.kt":   {"android/app/Main.kt": true, "x/android/Main.kt": true, "ios/Main.kt": false},
		"src/{a,b}/*.dart":     {"src/a/x.dart": true, "src/c/x.dart": false},
		"**/{lib,test}/**/*.x": {"pkg/lib/q/w.x": true, "pkg/bin/w.x": false},
	} {
		pattern := globPattern(glob)
		for file, want := range cases {
			if pattern.MatchString(file) != want {
				t.Errorf("%s ~ %s: want %v", glob, file, want)
			}
		}
	}
}
