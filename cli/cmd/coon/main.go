// Command coon is the coon CLI entry point.
package main

import (
	"fmt"
	"os"

	"github.com/coon/cli/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(int(cli.ExitCodeFor(err)))
	}
}
