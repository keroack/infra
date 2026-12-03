//go:build !linux

package cli

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

// confined runs the command as the engine's child. Only Linux gives a process a network of its
// own and withholds writes, so elsewhere the command keeps the host's network and may write.
func confined(request confineRequest, stderr io.Writer) (confineOutcome, error) {
	if request.networkOff {
		fmt.Fprintln(stderr, "confine: only Linux takes the network away; the command keeps it")
	}
	if request.readOnly {
		fmt.Fprintln(stderr, "confine: only Linux withholds writes; the command keeps them")
	}
	path, err := exec.LookPath(request.command[0])
	if err != nil {
		return confineOutcome{}, err
	}
	child := exec.Command(path, request.command[1:]...)
	child.Env = withoutEnv(os.Environ(), "KEROACK_CONFINE_REPORT")
	status, err := supervise(child)
	if err != nil {
		return confineOutcome{}, err
	}
	return confineOutcome{status: status}, nil
}

func confineInside([]string) (int, error) {
	return 1, Error{Msg: "confine --inside runs on Linux"}
}
