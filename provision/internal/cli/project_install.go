package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/keroack/infra/provision/internal/project"
)

// writeProjectInstallArguments supplies defaults only when the native parser requires a
// selection. The normal install command resolves these arguments before any provisioning.
func writeProjectInstallArguments(stdout, stderr io.Writer, args []string, platformID string, development project.Development) error {
	forwarded := append([]string{"install"}, args...)
	_, err := ParseCommand(forwarded, platformID)
	defaults := errors.Is(err, errSelectionRequired)
	if defaults {
		forwarded = []string{"install"}
		for _, capability := range development.Capabilities {
			forwarded = append(forwarded, "--capability", capability)
		}
		forwarded = append(forwarded, args...)
		_, err = ParseCommand(forwarded, platformID)
	}
	if err != nil {
		return err
	}
	if defaults {
		for _, note := range development.Notes {
			fmt.Fprintln(stderr, note)
		}
	}
	_, err = io.WriteString(stdout, strings.Join(forwarded, "\x00")+"\x00")
	return err
}
