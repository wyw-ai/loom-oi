//go:build linux || darwin || windows

package main

import (
	"fmt"
	"os"

	"github.com/wyw-ai/loom-oi/apps/shell/internal/terminal"
)

func main() {
	if err := terminal.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "shell worker:", err)
		os.Exit(1)
	}
}
