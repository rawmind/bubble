package cli

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"bubble/internal/config"
	"bubble/internal/logging"
	"bubble/internal/naming"
	"bubble/internal/vm"
)

var exportChanges = vm.ExportChanges

var exportCmd = &cobra.Command{
	Use:   "export",
	Short: "Export the agent's changes as a patch file you can apply on the host",
	Long: `Capture the agent's sandboxed changes as a patch file you can review and
apply on the host.

Runs "git diff --binary HEAD" from inside the sandbox container, relative
to HEAD, and writes the result to a fixed path:

    ~/.config/bubble/output/<slug>/changes.patch

Any previous export at that path is overwritten. Untracked files (never
staged with "git add") are listed as a warning and are always excluded
from the patch.

This command requires an existing sandbox — if none exists yet, run
"bubble shell" first. It also requires the host's "git rev-parse HEAD" to
match the sandbox's; if they differ, re-run "bubble shell" to resync the
workspace before exporting again.`,
	RunE: func(cmd *cobra.Command, args []string) error {

		if err := checkPreflight(); err != nil {
			return err
		}

		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("bubble: error: could not determine current directory: %w", err)
		}

		name, err := naming.NameWithPostfix(cwd)
		if err != nil {
			return err
		}

		cfg, err := newConfig(name)
		if err != nil {
			return err
		}

		if err := logging.AttachFile(cfg.LogFilePath()); err != nil {
			slog.Warn("could not open log file", "path", cfg.LogFilePath(), "err", err)
		}

		binding, hasBinding, err := config.ReadBinding(cfg)
		if err != nil {
			return err
		}

		vmName := name
		if hasBinding && binding.Mode == config.BindingModeShared {
			vmName = vm.SharedVMName
		}

		return exportChanges(vmName, cfg, cwd, vm.ExportOptions{})
	},
}
