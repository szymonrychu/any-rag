// Command any-rag is the single binary for the CLI, MCP server and HTTP service.
package main

import (
	"fmt"
	"os"

	"github.com/szymonrychu/any-rag/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(cli.ExitCode(err))
	}
}
