package main

import (
	"fmt"
	"os"

	"github.com/1steve78/mcp-hub/internal/cli"
)

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
