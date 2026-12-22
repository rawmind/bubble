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

It populates a durable sandbox workspace from your current project on first entry,
mounts your host credentials, and drops you into a shell with zero changes landing on
the host until you explicitly export a patch. The workspace persists across sessions;
"bubble reset" re-imports the host project into it.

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
