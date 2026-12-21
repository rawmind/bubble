package main

import (
	"errors"
	"fmt"
	"os"

	"bubble/internal/cli"
	"bubble/internal/logging"
	"bubble/internal/subprocess"
)

func exitCodeForError(err error) int {
	if err == nil {
		return 0
	}
	if silentErr, ok := errors.AsType[*subprocess.SilentExitError](err); ok {
		if silentErr.Code < 0 {
			fmt.Fprintln(os.Stderr, "bubble: warning: container session was terminated by a signal")
			return subprocess.BubbleFailureCode
		}
		return silentErr.Code
	}
	fmt.Fprintln(os.Stderr, err)
	if interrupted, ok := errors.AsType[*subprocess.InterruptedError](err); ok {
		return subprocess.SignalExitCode(interrupted.Signal)
	}
	return subprocess.BubbleFailureCode
}

func main() {
	err := cli.Execute()
	_ = logging.Close()
	os.Exit(exitCodeForError(err))
}
