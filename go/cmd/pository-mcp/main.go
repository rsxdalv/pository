// Command pository-mcp serves the workflow-generator MCP tools over stdio.
package main

import (
	"fmt"
	"os"

	"github.com/rsxdalv/pository/go/internal/mcp"
)

func main() {
	fmt.Fprintln(os.Stderr, "pository-action-mcp server running on stdio")
	if err := mcp.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "Server error:", err)
		os.Exit(1)
	}
}
