package main

import (
	"os"

	"github.com/keroack/infra/provision/internal/cli"
)

func main() {
	os.Exit(cli.RunEntrypoint(os.Args[1:], os.Stdout, os.Stderr))
}
