package cli

import (
	"errors"
	"fmt"
	"io"

	"github.com/keroack/infra/provision/internal/project"
)

func runProjectCreate(values map[string]string, infra string, stdout io.Writer) (int, error) {
	messages, err := project.Create(values["--root"], infra, values["--starter"], values["--name"], values["--platforms"])
	for _, message := range messages {
		if _, writeErr := fmt.Fprintln(stdout, message); writeErr != nil {
			return 1, writeErr
		}
	}
	if err != nil {
		return projectMutationStatus(err), err
	}
	return 0, nil
}

func projectMutationStatus(err error) int {
	var coded interface{ SignalExitCode() int }
	if errors.As(err, &coded) {
		return coded.SignalExitCode()
	}
	return 1
}
