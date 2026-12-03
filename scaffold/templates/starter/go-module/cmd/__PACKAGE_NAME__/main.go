// Command __PACKAGE_NAME__ prints the starter's greeting, or with --version the project's version.
package main

import (
	"fmt"
	"os"

	"__PACKAGE_NAME__"
	"__PACKAGE_NAME__/internal/greeting"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(__PACKAGE_NAME__.Version())
		return
	}
	fmt.Println(greeting.For("__PROJECT_TITLE__"))
}
