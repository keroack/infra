package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/keroack/infra/provision/internal/project"
)

func runProjectRefresh(root, infra string, check bool, stdout, stderr io.Writer) (int, error) {
	var problems, ignored, kept []string
	var err error
	if check {
		problems, ignored, kept, err = project.CheckRefresh(root, infra)
	} else {
		problems, kept, err = project.Refresh(root, infra)
	}
	prefix := ""
	if check {
		prefix = "drift: "
	}
	for _, problem := range problems {
		if _, err := fmt.Fprintf(stdout, "%s%s\n", prefix, problem); err != nil {
			return 1, err
		}
	}
	// A retired line misleads its readers: name each, until its project deletes it.
	if len(ignored) > 0 {
		if _, err := fmt.Fprintf(stderr, "notice: .keroack/project.toml's %s are ignored: Infra detects each part's toolchain; delete them (Infra's docs/consumer-contract.md, Migration)\n",
			strings.Join(ignored, ", ")); err != nil {
			return 1, err
		}
	}
	// A component's own stub stays its own: name each, which it keeps in step by hand.
	for _, path := range kept {
		if _, err := fmt.Fprintf(stderr, "notice: %s is the component's own, not Infra's rendering, and refresh leaves it: remove it for Infra's, or keep it in step with the component's version.txt by hand\n", path); err != nil {
			return 1, err
		}
	}
	if err != nil {
		return 1, err
	}
	if check && len(problems) > 0 {
		return 1, nil
	}
	return 0, nil
}
