// Package cli defines bubble's cobra command tree: the root command and its
// subcommands (currently only `shell`, D-01). This is the only package in
// the module that imports cobra — internal/naming, internal/subprocess,
// internal/preflight, and internal/config stay cobra-free so later phases
// can reuse them without pulling in the CLI layer.
package cli

import "github.com/spf13/cobra"

// rootCmd is bubble's top-level command. SilenceErrors and SilenceUsage are
// both set so cobra never prints its own "Error: ..." + usage block on a
// RunE error — main.go prints the already bubble: error:-formatted message
// itself, and printing it twice would be confusing and redundant.
var rootCmd = &cobra.Command{
	Use:   "bubble",
	Short: "Isolated AI agent sandboxes via Lima VM + gVisor",
	Long: `bubble spins up isolated AI agent sandboxes using Lima VM + gVisor containers.

It rsyncs your current project into the sandbox, mounts your host
credentials, and drops you into a shell where Claude Code and Cursor Agent
are ready to run — with zero changes landing on the host until you
explicitly export a patch.

Run "bubble shell" from any project directory to get started.`,
	SilenceErrors: true,
	SilenceUsage:  true,
	// RunE is explicitly set to print help on a bare "bubble" invocation.
	// This call is load-bearing: cobra's implicit zero-args-prints-help
	// default only applies when no RunE is set on root at all. The moment
	// any RunE is added here (e.g. a future phase adding root-level flags),
	// that implicit default silently disappears — this explicit cmd.Help()
	// call is what keeps `bubble` (no args) and `bubble --help` identical
	// (D-02, CLI-03).
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

// Execute runs the root command. Called by cmd/bubble/main.go.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	rootCmd.AddCommand(shellCmd)
}
