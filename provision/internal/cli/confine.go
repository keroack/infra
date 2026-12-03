package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
)

// A lane's tests run confined as their mode says: with the network off, which takes the local
// Docker daemon too, and read-only but for the runner's scratch and fresh temporary directories.
type confineRequest struct {
	networkOff bool
	readOnly   bool
	writable   []string
	temporary  []string
	command    []string
}

type confineOutcome struct {
	status   int
	readOnly bool
	offline  bool
}

type confineReport struct {
	Offline  *bool `json:"offline,omitempty"`
	ReadOnly *bool `json:"read_only,omitempty"`
}

// withoutEnv returns env without any entry for name.
func withoutEnv(env []string, name string) []string {
	prefix := name + "="
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func writeConfineReport(path string, request confineRequest, outcome confineOutcome) error {
	var report confineReport
	if request.networkOff {
		offline := outcome.offline
		report.Offline = &offline
	}
	if request.readOnly {
		readOnly := outcome.readOnly
		report.ReadOnly = &readOnly
	}
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

var confineUsage = Error{Msg: "confine takes [--network off] [--read-only [--writable PATH]... [--temporary VARIABLE]...] -- COMMAND"}

var variablePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// parseConfine reads `confine [--network off] [--read-only [--writable PATH]... [--temporary
// VARIABLE]...] -- COMMAND [ARGUMENT...]`.
func parseConfine(args []string) (confineRequest, error) {
	request := confineRequest{}
	for len(args) > 0 && args[0] != "--" {
		switch {
		case args[0] == "--network" && len(args) > 1 && args[1] == "off" && !request.networkOff:
			request.networkOff = true
		case args[0] == "--read-only" && !request.readOnly:
			request.readOnly = true
			args = args[1:]
			continue
		case args[0] == "--writable" && len(args) > 1 && args[1] != "--":
			request.writable = append(request.writable, args[1])
		case args[0] == "--temporary" && len(args) > 1 && variablePattern.MatchString(args[1]):
			request.temporary = append(request.temporary, args[1])
		default:
			return confineRequest{}, confineUsage
		}
		args = args[2:]
	}
	if len(args) < 2 || len(request.writable)+len(request.temporary) > 0 && !request.readOnly {
		return confineRequest{}, confineUsage
	}
	request.command = args[1:]
	return request, nil
}

func runConfine(args []string, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--inside" {
		return confineInside(args[1:])
	}
	request, err := parseConfine(args)
	if err != nil {
		return 1, err
	}
	outcome, err := confined(request, stderr)
	if errors.Is(err, exec.ErrNotFound) {
		return 127, err
	}
	if err != nil {
		return 1, err
	}
	if path := os.Getenv("KEROACK_CONFINE_REPORT"); path != "" && (request.readOnly || request.networkOff) {
		if err := writeConfineReport(path, request, outcome); err != nil {
			return 1, err
		}
	}
	return outcome.status, nil
}

// supervise runs the child to its end and forwards the signals the engine receives. The engine
// keeps no copy of the files it hands the child.
func supervise(child *exec.Cmd) (int, error) {
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	err := child.Start()
	for _, file := range child.ExtraFiles {
		_ = file.Close()
	}
	if err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()

	for {
		select {
		case err := <-done:
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				return 0, err
			}
			return exitStatus(child.ProcessState), nil
		case received := <-signals:
			_ = child.Process.Signal(received)
		}
	}
}

// exitStatus is a shell's reading of how a process ended: its code, or 128 and the signal
// that killed it.
func exitStatus(state *os.ProcessState) int {
	if waited, ok := state.Sys().(syscall.WaitStatus); ok && waited.Signaled() {
		return 128 + int(waited.Signal())
	}
	return state.ExitCode()
}
