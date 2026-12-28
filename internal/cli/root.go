package cli

import (
	"github.com/spf13/cobra"

	"bubble/internal/logging"
	"bubble/internal/version"
)

var rootCmd = &cobra.Command{
	Use:     "bubble",
	Version: version.Info(),
	Short:   "Isolated AI agent sandboxes via Lima VM + gVisor",
	Long: `bubble spins up isolated AI agent sandboxes using Lima VM + gVisor containers.

	[Host] => [Lima VM] => [gVisor container] => [your code here]

It copies your current project into the sandbox on first entry and drops you into a shell
there. Nothing changes on the host until you explicitly export a patch. The copy persists
across sessions; "bubble reset" copies the host project in again.

Your host's own logins are not used. You log in to the agent once, inside the sandbox.

Run "bubble shell" from any project directory to get started.`,
	SilenceErrors: true,
	SilenceUsage:  true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		logging.Init()
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

func Execute() error {
	return rootCmd.Execute()
}

func init() {
	rootCmd.SetVersionTemplate("bubble {{.Version}}\n")
	rootCmd.AddCommand(shellCmd)
	rootCmd.AddCommand(runCmd)
	rootCmd.AddCommand(exportCmd)
	rootCmd.AddCommand(destroyCmd)
	rootCmd.AddCommand(resetCmd)
	rootCmd.AddCommand(statusCmd)
	rootCmd.AddCommand(composeCmd)
	rootCmd.AddCommand(lsCmd)
	rootCmd.AddCommand(repoCmd)
}
