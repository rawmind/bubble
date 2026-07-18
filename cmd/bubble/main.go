// Command bubble is the entrypoint for the bubble CLI — a thin wrapper
// around internal/cli's cobra command tree.
package main

import (
	"errors"
	"fmt"
	"os"

	"bubble/internal/cli"
	"bubble/internal/subprocess"
)

// exitCodeForError decides bubble's own process exit code for err. A nil err
// is success (0). A *subprocess.SilentExitError signals a normal non-zero
// subprocess/session exit that is not a bubble-level failure — its Code is
// passed straight through as bubble's own exit code, with no "bubble: error:"
// line printed. Any other error is a genuine bubble-level failure: it is
// printed to stderr (already formatted as "bubble: error: ..." by the
// internal package that produced it) and 1 is returned.
func exitCodeForError(err error) int {
	if err == nil {
		return 0
	}

	var silentErr *subprocess.SilentExitError
	if errors.As(err, &silentErr) {
		return silentErr.Code
	}

	// cobra will NOT print this itself — rootCmd sets SilenceErrors, so
	// this is the single place an error reaches the user, already
	// formatted as "bubble: error: ..." by the internal package that
	// produced it.
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func main() {
	os.Exit(exitCodeForError(cli.Execute()))
}
