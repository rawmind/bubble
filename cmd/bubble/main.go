// Command bubble is the entrypoint for the bubble CLI — a thin wrapper
// around internal/cli's cobra command tree.
package main

import (
	"fmt"
	"os"

	"bubble/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		// cobra will NOT print this itself — rootCmd sets SilenceErrors, so
		// this is the single place an error reaches the user, already
		// formatted as "bubble: error: ..." by the internal package that
		// produced it.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
