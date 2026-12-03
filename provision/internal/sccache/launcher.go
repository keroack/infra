package sccache

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// HelperCommand identifies the engine's dedicated ExecServer entrypoint, not a shell.
type HelperCommand struct {
	Path string
	Args []string
}

// Launcher is inert until explicitly called. It consumes caller-admitted paths and a
// verified executable; it selects neither cache roots nor a platform sharing arrangement.
// Timeout bounds lifecycle waits, not compiler execution. No platform activation is implied.
type Launcher struct {
	Context Context
	Helper  HelperCommand
	Timeout time.Duration
}
type Invocation struct {
	Args           []string
	Env            []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Values identify passive commands; lifecycle and distributed-configuration commands are excluded.
var clientOptions = map[string]bool{
	"--show-stats": true, "-s": true, "--show-adv-stats": true,
	"--version": true, "-V": true, "--help": true, "-h": true,
	"--zero-stats": false, "-z": false, "--dist-status": false,
}

func validateInvocation(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing sccache client arguments")
	}
	if args[0] == "--" {
		if len(args) == 1 {
			return fmt.Errorf("missing sccache compiler after --")
		}
		return nil
	}
	if strings.HasPrefix(args[0], "-") {
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--stats-format=json", "--stats-format=text":
			case "--stats-format":
				i++
				if i == len(args) || (args[i] != "json" && args[i] != "text") {
					return fmt.Errorf("invalid managed statistics format")
				}
			default:
				if _, known := clientOptions[args[i]]; !known {
					return fmt.Errorf("unsupported managed sccache option %q; use managed lifecycle helpers", args[i])
				}
			}
		}
	}
	return nil
}
