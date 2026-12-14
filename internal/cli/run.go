package cli

import (
	"github.com/spf13/cobra"
)

var noSyncFlag bool

func init() {
	runCmd.Flags().StringVarP(&dockerfileFlag, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
	runCmd.Flags().StringArrayVar(&presetFlag, "preset", nil, "select a tool preset for this sandbox (repeatable; order is install order)")
	runCmd.Flags().BoolVar(&sharedFlag, "shared", false, "run this project inside the single global shared VM (bubble-shared) instead of a per-project VM")
	runCmd.Flags().StringVar(&networkFlag, "network", "", "attach the sandbox container to this CNI network (created if missing); overrides the auto-joined project network")
	runCmd.Flags().BoolVar(&noSyncFlag, "no-sync", false, "run against the workspace as the last session left it, without re-syncing the host project into it")
	runCmd.Flags().SetInterspersed(false)
}

var runCmd = &cobra.Command{
	Use:   "run [flags] [--] <command> [args...]",
	Short: "Run one command non-interactively inside the project sandbox",
	Long: `Run a single command inside the project sandbox without a terminal, then exit
with the command's exit code.

"bubble run" prepares the sandbox exactly as "bubble shell" does: same VM, image,
presets, gVisor runtime and network. Before the command runs, the host project is
re-synced into the sandbox workspace, which discards any sandbox changes that were
not exported; pass --no-sync to run against the workspace as the last session left it.

Standard input, output and error are passed through, so the command can be piped
and scripted. Arguments are passed as-is, never re-parsed by a shell. Use "--" to
separate bubble's flags from the command's own.

This is a mutating command: it may create the VM, build the image and re-sync the
workspace. Its output was produced inside the sandbox and is untrusted; keep
"bubble export --apply" a step a person reviews.

Examples:
  bubble run --preset claude-code -- claude -p "Do the task in .handoff/TASK.md"
  bubble run --no-sync -- git status --short`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		target, err := prepareSandbox()
		if err != nil {
			return err
		}

		if err := recordSharedBinding(target.cfg); err != nil {
			return err
		}

		return runVMCommand(target.vmName, target.cfg, target.cwd, networkFlag, args, !noSyncFlag)
	},
}
