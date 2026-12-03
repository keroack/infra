package cli

import (
	"io"
	"os"
	"path/filepath"

	"github.com/keroack/infra/provision/internal/hook"
	"github.com/keroack/infra/provision/internal/strategy"
)

// runHook answers one harness event: `hook HARNESS --root PROJECT_ROOT`, the event on standard
// input. Sessions' records live in the user's state directory, outside every checkout.
func runHook(args []string, stdin io.Reader, stdout, stderr io.Writer, platformID, infra string) (int, error) {
	if len(args) != 3 || args[1] != "--root" || !filepath.IsAbs(args[2]) {
		return 1, Error{Msg: "hook takes HARNESS --root ABSOLUTE_PROJECT_ROOT"}
	}
	state := ""
	if layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment()); err == nil {
		state = layout.State
	}
	request := hook.Request{Harness: args[0], Root: args[2], State: state, Getenv: os.Getenv}
	if err := hook.Run(request, stdin, stdout, stderr); err != nil {
		return 1, err
	}
	return 0, nil
}
