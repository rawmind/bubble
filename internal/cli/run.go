package cli

import (
	"github.com/spf13/cobra"

	"bubble/internal/vm"
)

var syncFlag bool
var noSyncFlag bool

func runWorkspaceMode() vm.WorkspaceMode {
	switch {
	case syncFlag:
		return vm.WorkspaceSync
	case noSyncFlag:
		return vm.WorkspaceNoSync
	default:
		return vm.WorkspaceResume
	}
}

func init() {
	runCmd.Flags().StringVarP(&workspaceFlag, "workspace", "w", "", workspaceFlagUsage)
	_ = runCmd.RegisterFlagCompletionFunc("workspace", completeWorkspaceNames)
	runCmd.Flags().StringVarP(&dockerfileFlag, "file", "f", "", "build the sandbox image from this Dockerfile instead of the embedded default")
	runCmd.Flags().StringArrayVar(&presetFlag, "preset", nil, "select a tool preset by name (current folder, then ~/.config/bubble/presets/, then built-ins) or by path (repeatable; order is install order)")
	_ = runCmd.RegisterFlagCompletionFunc("preset", completePresetNames)
	runCmd.Flags().BoolVar(&sharedFlag, "shared", false, "run this project inside the single global shared VM (bubble-shared) instead of a per-project VM")
	runCmd.Flags().StringArrayVar(&withFlag, "with", nil, "add another repo to the workspace at ~/bubble/<name>: <path>[=<name>][:rw|:ro] (repeatable; remembered for later starts). Read-only unless :rw is given; :rw or :ro on a repo already added changes its mode. Read-only is not private: the agent can read and send out anything in it")
	runCmd.Flags().StringVar(&asFlag, "as", "", "name of this project's folder under ~/bubble in the sandbox (default: the host folder's name)")
	runCmd.Flags().StringVar(&networkFlag, "network", "", "attach the sandbox container to this CNI network (created if missing); overrides the auto-joined project network")
	runCmd.Flags().BoolVar(&noSyncFlag, "no-sync", false, "never copy the host project in, even on first use")
	runCmd.Flags().BoolVar(&syncFlag, "sync", false, "copy the host project in first, discarding sandbox changes that were not exported")
	runCmd.MarkFlagsMutuallyExclusive("sync", "no-sync")
	runCmd.Flags().SetInterspersed(false)
}

var runCmd = &cobra.Command{
	Use:   "run [flags] [--] <command> [args...]",
	Short: "Run one command non-interactively inside the project sandbox",
	Long: `Run a single command inside the project sandbox without a terminal, then exit
with the command's exit code.

"bubble run" prepares the sandbox exactly as "bubble shell" does: same VM, image,
presets, gVisor runtime and network. The command runs against the workspace as the
last session left it; the host project is copied in on first use only. Pass --sync to
copy it in again first, which discards any sandbox changes that were not exported and
is refused while a session, compose stack or export for this project is live.

Standard input, output and error are passed through, so the command can be piped
and scripted. Arguments are passed as-is, never re-parsed by a shell. Use "--" to
separate bubble's flags from the command's own.

This is a mutating command: it may create the VM, build the image and copy the
host project into the workspace. Its output was produced inside the sandbox and is untrusted; keep
"bubble export --apply" a step a person reviews.

Examples:
  bubble run --preset claude-code -- claude -p "Do the task in .handoff/TASK.md"
  bubble run --sync -- make test
  bubble run -- git status --short
  bubble run -w acme -- make test`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		target, err := prepareSandbox()
		if err != nil {
			return err
		}

		if err := recordSharedBinding(target); err != nil {
			return err
		}

		return runVMCommand(target.vmName, target.cfg, target.cwd, networkFlag, args, runWorkspaceMode())
	},
}
