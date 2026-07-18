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
		// exec.ExitError.ExitCode() returns -1 when the process was
		// terminated by a signal rather than exiting normally (WR-04).
		// os.Exit(-1) on POSIX systems truncates/masks the visible process
		// exit status (typically to 255) with no indication of what
		// happened, and is indistinguishable from any other generic bubble
		// failure. Surface a clear warning and a stable, meaningful exit
		// code instead of passing the negative value through unvalidated.
		if silentErr.Code < 0 {
			fmt.Fprintln(os.Stderr, "bubble: warning: container session was terminated by a signal")
			return 1
		}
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
