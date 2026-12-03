package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/keroack/infra/provision/internal/host"
	"github.com/keroack/infra/provision/internal/strategy"
)

// RunEntrypoint resolves native frontend dispatch using the actual executable,
// then runs the engine with fixed arguments followed by untouched caller argv, as
// the engine the dispatch names.
func RunEntrypoint(args []string, stdout, stderr io.Writer) int {
	executable, err := os.Executable()
	var engine string
	if err == nil {
		var platformID string
		platformID, err = host.Native()
		if err == nil {
			args, engine, err = strategy.ManagedDispatch(executable, platformID, args)
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", err)
		return 1
	}
	return RunWith(args, stdout, stderr, Options{Engine: engine})
}
